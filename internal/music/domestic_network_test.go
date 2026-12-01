package music

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func domesticTestSOCKS(t *testing.T, upstream string, address [4]byte) (string, func() []string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var targets []string
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				greeting := make([]byte, 2)
				if _, e := io.ReadFull(conn, greeting); e != nil {
					return
				}
				methods := make([]byte, int(greeting[1]))
				if _, e := io.ReadFull(conn, methods); e != nil {
					return
				}
				conn.Write([]byte{5, 0})
				request := make([]byte, 4)
				if _, e := io.ReadFull(conn, request); e != nil {
					return
				}
				var host string
				switch request[3] {
				case 1:
					b := make([]byte, 4)
					if _, e := io.ReadFull(conn, b); e != nil {
						return
					}
					host = net.IP(b).String()
				case 3:
					var size [1]byte
					if _, e := io.ReadFull(conn, size[:]); e != nil {
						return
					}
					b := make([]byte, int(size[0]))
					if _, e := io.ReadFull(conn, b); e != nil {
						return
					}
					host = string(b)
				default:
					return
				}
				var port [2]byte
				if _, e := io.ReadFull(conn, port[:]); e != nil {
					return
				}
				target := net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(port[:])))
				mu.Lock()
				targets = append(targets, target)
				mu.Unlock()
				conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				if target == "223.5.5.5:53" {
					for {
						var length [2]byte
						if _, e := io.ReadFull(conn, length[:]); e != nil {
							return
						}
						data := make([]byte, int(binary.BigEndian.Uint16(length[:])))
						if _, e := io.ReadFull(conn, data); e != nil {
							return
						}
						var query dnsmessage.Message
						if query.Unpack(data) != nil {
							return
						}
						reply := dnsmessage.Message{Header: dnsmessage.Header{ID: query.ID, Response: true, RecursionDesired: true, RecursionAvailable: true}, Questions: query.Questions}
						for _, q := range query.Questions {
							if q.Type == dnsmessage.TypeA {
								reply.Answers = append(reply.Answers, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60}, Body: &dnsmessage.AResource{A: address}})
							}
						}
						packed, e := reply.Pack()
						if e != nil {
							return
						}
						binary.BigEndian.PutUint16(length[:], uint16(len(packed)))
						conn.Write(length[:])
						conn.Write(packed)
					}
				}
				if target != "93.184.216.34:80" {
					return
				}
				dest, e := net.Dial("tcp", upstream)
				if e != nil {
					return
				}
				defer dest.Close()
				go io.Copy(dest, conn)
				io.Copy(conn, dest)
			}()
		}
	}()
	return "socks5://" + listener.Addr().String(), func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, targets...) }
}

func TestDomesticRouteUsesRemoteDNSAndPinsDownload(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://127.0.0.1/private", 302)
			return
		}
		io.WriteString(w, "complete-audio")
	}))
	defer upstream.Close()
	raw, targets := domesticTestSOCKS(t, strings.TrimPrefix(upstream.URL, "http://"), [4]byte{93, 184, 216, 34})
	current := raw
	c := NewCatalog()
	defer c.Close()
	c.DomesticProxy = func(context.Context) (string, error) { return current, nil }
	ctx, route, err := c.pinDomesticRoute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Updating the configured exit must not reissue an old source through it.
	current = "socks5://127.0.0.1:1"
	pinned, err := c.domesticRoute(ctx)
	if err != nil || pinned != route {
		t.Fatal("request route changed", err)
	}
	m, err := NewMedia(t.TempDir(), "", func() *Catalog { return c })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	path, err := m.download(context.Background(), AudioSource{URL: "http://audio.example/track", Provider: "qq", domestic: route})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "complete-audio" {
		t.Fatal(string(data), err)
	}
	seen := strings.Join(targets(), ",")
	if !strings.Contains(seen, "223.5.5.5:53") || !strings.Contains(seen, "93.184.216.34:80") {
		t.Fatal("DNS and audio did not share proxy", seen)
	}
	if _, err = m.download(context.Background(), AudioSource{URL: "http://audio.example/redirect", Provider: "qq", domestic: route}); err == nil {
		t.Fatal("private redirect accepted")
	}
}

func TestDomesticRouteRejectsPrivateRemoteDNSAndTunnelFailure(t *testing.T) {
	raw, targets := domesticTestSOCKS(t, "", [4]byte{127, 0, 0, 1})
	route, err := newDomesticRoute(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer route.transport.CloseIdleConnections()
	client := &http.Client{Transport: route.transport, Timeout: 2 * time.Second}
	if _, err = client.Get("http://audio.example/"); err == nil || !strings.Contains(err.Error(), "保留网络") {
		t.Fatal("private DNS result accepted", err)
	}
	for _, target := range targets() {
		if target != "223.5.5.5:53" {
			t.Fatal("private destination was dialed", target)
		}
	}
	c := NewCatalog()
	defer c.Close()
	c.DomesticProxy = func(context.Context) (string, error) { return "", fmt.Errorf("SSH unavailable") }
	if _, err = c.Search(context.Background(), "qq", "test", 1); err == nil || !strings.Contains(err.Error(), "SSH unavailable") {
		t.Fatal("failed tunnel silently used direct networking", err)
	}
}

func TestDomesticAvatarUsesSSHRoute(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		png.Encode(w, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	}))
	defer upstream.Close()
	raw, targets := domesticTestSOCKS(t, strings.TrimPrefix(upstream.URL, "http://"), [4]byte{93, 184, 216, 34})
	c := NewCatalog()
	defer c.Close()
	c.DomesticProxy = func(context.Context) (string, error) { return raw, nil }
	m, err := NewMedia(t.TempDir(), "", func() *Catalog { return c })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	avatar, err := m.coverAvatar(context.Background(), "http://audio.example/cover.png", "qq")
	if err != nil || len(avatar) == 0 {
		t.Fatal("domestic avatar did not use SSH route", err)
	}
	if !strings.Contains(strings.Join(targets(), ","), "93.184.216.34:80") {
		t.Fatal("cover bypassed SOCKS", targets())
	}
}
