package panel

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueryStopsInvalidCredentialsAndBanRetries(t *testing.T) {
	for _, code := range []string{"520", "3329"} {
		t.Run(code, func(t *testing.T) {
			var attempts atomic.Int32
			address := fakeQuery(t, func(cmd string, _ map[string]string) (string, bool) {
				if cmd == "login" {
					attempts.Add(1)
					return "error id=" + code + " msg=blocked extra_msg=you\\smay\\sretry\\sin\\s200\\sseconds\n\r", true
				}
				return "", false
			})
			pool := &QueryPool{}
			defer pool.Close()
			server := Server{ID: "local", QueryAddress: address, Username: "bad", Password: "wrong", ServerID: 1}
			for range 3 {
				if _, e := pool.Do(context.Background(), server, "version", nil, nil); e == nil {
					t.Fatal("failure hidden")
				}
			}
			if attempts.Load() != 1 {
				t.Fatalf("retried blocked credentials %d times", attempts.Load())
			}
			if code == "3329" {
				_, e := pool.Do(context.Background(), server, "version", nil, nil)
				if !strings.Contains(e.Error(), "等待") {
					t.Fatal(e)
				}
			}
			pool.Invalidate(server.ID)
			_, _ = pool.Do(context.Background(), server, "version", nil, nil)
			if attempts.Load() != 2 {
				t.Fatal("saved connection cannot retry")
			}
		})
	}
}

func TestIdleQueryRecoveryDoesNotReplayMutations(t *testing.T) {
	for _, idle := range []bool{true, false} {
		t.Run(fmt.Sprint("idle=", idle), func(t *testing.T) {
			var connections, mutations atomic.Int32
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					connections.Add(1)
					go func() {
						defer conn.Close()
						fmt.Fprint(conn, "TS3\nWelcome\n")
						scanner := bufio.NewScanner(conn)
						for scanner.Scan() {
							name := strings.Fields(scanner.Text())[0]
							if name == "channeledit" {
								mutations.Add(1)
								if !idle {
									return
								}
							}
							fmt.Fprint(conn, "error id=0 msg=ok\n")
						}
					}()
				}
			}()
			pool := &QueryPool{}
			defer pool.Close()
			server := Server{ID: "idle-check", QueryAddress: listener.Addr().String(), ServerID: 1}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err = pool.Do(ctx, server, "version", nil, nil); err != nil {
				t.Fatal(err)
			}
			client := pool.clients[server.ID]
			before := client.connectionID
			if idle {
				client.mu.Lock()
				client.conn.Close() // Keep a stale socket in the pool, as after an idle disconnect.
				client.lastUsed = time.Now().Add(-2 * time.Minute)
				client.mu.Unlock()
			}
			_, err = pool.Do(ctx, server, "channeledit", map[string]string{"cid": "1", "channel_name": "example"}, nil)
			if idle {
				if err != nil || connections.Load() != 2 || before == client.connectionID {
					t.Fatalf("idle reconnect failed: %v connections=%d", err, connections.Load())
				}
			} else if err == nil || !strings.Contains(err.Error(), "操作结果未确认") || connections.Load() != 1 {
				t.Fatalf("uncertain write replayed or hidden: %v connections=%d", err, connections.Load())
			}
			if mutations.Load() != 1 {
				t.Fatalf("requested write executed %d times", mutations.Load())
			}
		})
	}
}
