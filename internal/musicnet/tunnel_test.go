package musicnet

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The subprocess speaks just enough SOCKS5 to exercise lifecycle and real CONNECT
// handling without contacting any SSH server or public network endpoint.
func TestSSHHelperProcess(t *testing.T) {
	if os.Getenv("TSAIO_MUSICNET_HELPER") != "1" {
		return
	}
	args := os.Args
	for _, arg := range args {
		if arg == "-G" {
			fmt.Print("hostname controlled.example\nuser controlled\nport 12121\nidentityfile /controlled/key\n")
			os.Exit(0)
		}
	}
	if os.Getenv("TSAIO_MUSICNET_SCENARIO") == "hostkey" {
		fmt.Fprint(os.Stderr, strings.Repeat("private diagnostic secret ", 10000)+"Host key verification failed.\n")
		os.Exit(1)
	}
	address := ""
	for i, arg := range args {
		if arg == "-D" && i+1 < len(args) {
			address = args[i+1]
		}
	}
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		os.Exit(2)
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			os.Exit(3)
		}
		go func() {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			var greeting [3]byte
			if _, err := io.ReadFull(conn, greeting[:]); err != nil || greeting != [3]byte{5, 1, 0} {
				return
			}
			_, _ = conn.Write([]byte{5, 0})
			var header [4]byte
			if _, err := io.ReadFull(conn, header[:]); err != nil || header[0] != 5 || header[1] != 1 || header[3] != 3 {
				return
			}
			var length [1]byte
			if _, err := io.ReadFull(conn, length[:]); err != nil {
				return
			}
			target := make([]byte, int(length[0])+2)
			if _, err := io.ReadFull(conn, target); err != nil {
				return
			}
			if marker := os.Getenv("TSAIO_MUSICNET_CONNECT_MARKER"); marker != "" {
				_ = os.WriteFile(marker, []byte(fmt.Sprintf("%s:%d", target[:len(target)-2], binary.BigEndian.Uint16(target[len(target)-2:]))), 0600)
			}
			status := byte(0)
			if os.Getenv("TSAIO_MUSICNET_SCENARIO") == "deny-connect" {
				status = 5
			}
			_, _ = conn.Write([]byte{5, status, 0, 1, 127, 0, 0, 1, 0, 0})
		}()
	}
}

func controlledTunnel(t *testing.T, scenario string) (*Tunnel, string, *[][]string, *sync.Mutex) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "connected")
	tunnel := NewTunnel()
	var mu sync.Mutex
	var calls [][]string
	tunnel.command = func(ctx context.Context, args ...string) *exec.Cmd {
		mu.Lock()
		calls = append(calls, append([]string(nil), args...))
		mu.Unlock()
		command := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestSSHHelperProcess$", "--"}, args...)...)
		command.Env = append(os.Environ(), "TSAIO_MUSICNET_HELPER=1", "TSAIO_MUSICNET_SCENARIO="+scenario, "TSAIO_MUSICNET_CONNECT_MARKER="+marker)
		return command
	}
	t.Cleanup(tunnel.Close)
	return tunnel, marker, &calls, &mu
}

func TestTunnelSharedLifecycleAndSOCKSConnect(t *testing.T) {
	tunnel, marker, calls, mu := controlledTunnel(t, "success")
	config := Config{Enabled: true, Mode: "manual", Host: "controlled.example", User: "root", Port: 12121, IdentityFile: "/controlled/key"}
	if err := tunnel.Configure(config); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	results := make(chan string, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			url, err := tunnel.ProxyURL(ctx)
			if err != nil {
				results <- err.Error()
				return
			}
			results <- url
		}()
	}
	wg.Wait()
	close(results)
	first := ""
	for result := range results {
		if !strings.HasPrefix(result, "socks5://127.0.0.1:") || (first != "" && result != first) {
			t.Fatalf("requests did not share one local tunnel: %q, %q", first, result)
		}
		first = result
	}
	if err := tunnel.Test(ctx); err != nil {
		t.Fatal(err)
	}
	connected, err := os.ReadFile(marker)
	if err != nil || string(connected) != "mobi.kuwo.cn:80" {
		t.Fatalf("test never performed SOCKS CONNECT: %q, %v", connected, err)
	}
	mu.Lock()
	all := append([][]string(nil), (*calls)...)
	mu.Unlock()
	starts := 0
	for _, args := range all {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "-nNT") {
			starts++
			for _, required := range []string{"-D 127.0.0.1:", "StrictHostKeyChecking=yes", "BatchMode=yes", "ExitOnForwardFailure=yes", "ServerAliveInterval=20", "Compression=no", "ControlMaster=no", "ControlPath=none", "-p 12121", "-i /controlled/key"} {
				if !strings.Contains(joined, required) {
					t.Errorf("SSH command lacks %q: %s", required, joined)
				}
			}
		}
	}
	if starts != 1 || tunnel.Status().State != "ready" {
		t.Fatalf("starts=%d status=%+v", starts, tunnel.Status())
	}
	tunnel.mu.Lock()
	previousDone := tunnel.done
	tunnel.mu.Unlock()
	if raw, err := tunnel.Reconnect(ctx); err != nil || !strings.HasPrefix(raw, "socks5://127.0.0.1:") {
		t.Fatalf("reconnect failed: %q %v", raw, err)
	}
	select {
	case <-previousDone:
	default:
		t.Fatal("reconnect did not reap the previous SSH child")
	}
	tunnel.mu.Lock()
	done := tunnel.done
	tunnel.mu.Unlock()
	tunnel.Close()
	select {
	case <-done:
	default:
		t.Fatal("SSH subprocess was not reaped on close")
	}
	if _, err := tunnel.ProxyURL(ctx); err == nil {
		t.Fatal("closed tunnel reused")
	}
}

func TestTunnelFailureNeverBecomesDirectAndDiagnosticsAreBounded(t *testing.T) {
	tunnel, _, _, _ := controlledTunnel(t, "hostkey")
	if err := tunnel.Configure(Config{Enabled: true, Mode: "ssh_config", Host: "test"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := tunnel.ProxyURL(ctx)
	if raw != "" || err == nil || !strings.Contains(err.Error(), "公钥") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("failure was hidden or diagnostic leaked: %q %v", raw, err)
	}
	if tunnel.Status().State != "error" {
		t.Fatal(tunnel.Status())
	}
	output := &boundedOutput{limit: 4096}
	_, _ = output.Write([]byte(strings.Repeat("a", 1<<20)))
	_, _ = output.Write([]byte("tail"))
	if len(output.Bytes()) != 4096 || !strings.HasSuffix(output.String(), "tail") {
		t.Fatal("SSH diagnostic buffer grew beyond its limit")
	}
}

func TestTunnelTestRequiresSuccessfulDestinationConnect(t *testing.T) {
	tunnel, _, _, _ := controlledTunnel(t, "deny-connect")
	if err := tunnel.Configure(Config{Enabled: true, Mode: "manual", Host: "test", Port: 22}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tunnel.Test(ctx); err == nil || !strings.Contains(err.Error(), "国内音源") {
		t.Fatalf("SOCKS greeting was mistaken for outbound connectivity: %v", err)
	}
}

func TestTunnelDisableStopsChildAndAllowsExplicitDirect(t *testing.T) {
	tunnel, _, _, _ := controlledTunnel(t, "success")
	if err := tunnel.Configure(Config{Enabled: true, Mode: "manual", Host: "test", Port: 22}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := tunnel.ProxyURL(ctx); err != nil {
		t.Fatal(err)
	}
	tunnel.mu.Lock()
	done := tunnel.done
	tunnel.mu.Unlock()
	if err := tunnel.Configure(DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Fatal("disabling did not reap child")
	}
	if raw, err := tunnel.ProxyURL(ctx); raw != "" || err != nil || tunnel.Status().State != "disabled" {
		t.Fatalf("explicit direct route failed: %q %v %+v", raw, err, tunnel.Status())
	}
}
