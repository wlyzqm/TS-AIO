package teamspeak_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
	"github.com/honeybbq/teamspeak-go/crypto"
)

// Explicit opt-in. The relay only drops this test client's datagrams; the real
// server and the deployed bot keep their original network configuration.
func TestLiveHandshakePacketLoss(t *testing.T) {
	address := os.Getenv("TSAIO_TEST_RECOVERY_ADDRESS")
	if address == "" {
		t.Skip("explicit local TS recovery test opt-in required")
	}
	target, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := net.DialUDP("udp", nil, target)
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	relay, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	var mu sync.Mutex
	var peer *net.UDPAddr
	dropped := make(map[string]bool)
	var workers sync.WaitGroup
	workers.Add(2)
	defer func() { relay.Close(); upstream.Close(); workers.Wait() }()
	go func() {
		defer workers.Done()
		buf := make([]byte, 4096)
		for {
			n, from, e := relay.ReadFromUDP(buf)
			if e != nil {
				return
			}
			mu.Lock()
			peer = from
			key := ""
			if n > 13 && buf[12]&15 == 8 {
				key = string(buf[:n])
			}
			if n > 13 && buf[12]&15 == 2 && buf[8] == 0 && buf[9] == 1 {
				key = "clientek"
			}
			drop := key != "" && !dropped[key] && len(dropped) < 8
			if drop {
				dropped[key] = true
			}
			mu.Unlock()
			if !drop {
				if _, e = upstream.Write(buf[:n]); e != nil {
					return
				}
			}
		}
	}()
	go func() {
		defer workers.Done()
		buf := make([]byte, 4096)
		for {
			n, e := upstream.Read(buf)
			if e != nil {
				return
			}
			mu.Lock()
			to := peer
			mu.Unlock()
			if to != nil {
				if _, e = relay.WriteToUDP(buf[:n], to); e != nil {
					return
				}
			}
		}
	}()
	identity, err := crypto.GenerateIdentity(8)
	if err != nil {
		t.Fatal(err)
	}
	c := ts.NewClient(identity, relay.LocalAddr().String(), "TS-AIO Recovery Check", ts.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer c.Disconnect()
	began := time.Now()
	if err = c.Connect(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err = c.WaitConnected(ctx); err != nil {
		t.Fatal("handshake did not recover from packet loss", err)
	}
	// Query a real reply after the key transition and asynchronous client update.
	info, err := c.GetClientInfo(c.ClientID())
	if err != nil || info["client_unique_identifier"] != crypto.GetUidFromPublicKey(identity.PublicKeyBase64()) {
		t.Fatal("post-handshake command failed", err, info["client_unique_identifier"])
	}
	time.Sleep(6 * time.Second)
	if _, err = c.GetClientInfo(c.ClientID()); err != nil {
		t.Fatal("command after keepalive", err)
	}
	mu.Lock()
	count, ek := len(dropped), dropped["clientek"]
	mu.Unlock()
	if count < 3 || !ek {
		t.Fatal("packet loss scenarios were not exercised", count, ek)
	}
	t.Logf("handshake_recovered dropped=%d clientek_dropped=%v client_id=%d elapsed=%s", count, ek, c.ClientID(), time.Since(began).Round(time.Millisecond))
}
