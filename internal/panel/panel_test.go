package panel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/honeybbq/teamspeak-go/commands"
)

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	c, created, e := LoadConfig(path)
	if e != nil || !created {
		t.Fatalf("create: %v", e)
	}
	if c.Listen != "0.0.0.0:56000" || !ValidPassword(c.Admin.Password) {
		t.Fatal("invalid defaults")
	}
	c2, created, e := LoadConfig(path)
	if e != nil || created || c2.Admin.Password != c.Admin.Password {
		t.Fatal("existing config was changed")
	}
	for _, p := range []string{"short", strings.Repeat("a", 31), strings.Repeat("a", 32) + "!", strings.Repeat("中", 32)} {
		if ValidPassword(p) {
			t.Fatal("invalid password accepted")
		}
	}
	if !ValidPassword(strings.Repeat("Ab12", 32)) {
		t.Fatal("long alphanumeric password rejected")
	}
	if e = os.WriteFile(path, []byte("admin:\n  password: short\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, _, e = LoadConfig(path); e == nil {
		t.Fatal("weak config accepted")
	}
}

func fakeQuery(t *testing.T, handlers ...func(string, map[string]string) (string, bool)) string {
	t.Helper()
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				fmt.Fprint(conn, "TS3\n\rWelcome\n\r")
				scanner := bufio.NewScanner(conn)
				for scanner.Scan() {
					cmd := commands.ParseCommand(scanner.Text())
					handled := false
					for _, handler := range handlers {
						if response, ok := handler(cmd.Name, cmd.Params); ok {
							fmt.Fprint(conn, response+"error id=0 msg=ok\n\r")
							handled = true
							break
						}
					}
					if handled {
						continue
					}
					switch cmd.Name {
					case "login":
						if cmd.Params["client_login_password"] != "some pa\\ss|word" {
							fmt.Fprint(conn, "error id=520 msg=invalid\\slogin\n\r")
							continue
						}
					case "version":
						fmt.Fprint(conn, "version=3.13.7 platform=Linux\n\r")
					case "channellist":
						fmt.Fprint(conn, "cid=1 channel_name=Room\\sOne|cid=2 channel_name=Room\\sTwo\n\r")
					}
					fmt.Fprint(conn, "error id=0 msg=ok\n\r")
				}
			}()
		}
	}()
	return listener.Addr().String()
}

func TestConsoleAuthorizationAndPersistence(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	c, _, e := LoadConfig(configPath)
	if e != nil {
		t.Fatal(e)
	}
	a, e := NewApp(c, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	server := httptest.NewServer(a)
	defer server.Close()
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, input any, withCSRF bool) (int, []byte) {
		t.Helper()
		b, _ := json.Marshal(input)
		req, e := http.NewRequest(method, server.URL+path, bytes.NewReader(b))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if withCSRF {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		for _, v := range res.Cookies() {
			if v.Name == "tsaio_session" {
				cookie = v
				if !v.HttpOnly || v.SameSite != http.SameSiteLaxMode {
					t.Fatal("unsafe session cookie")
				}
			}
		}
		return res.StatusCode, body
	}
	assertStatus := func(want, got int, body []byte) {
		t.Helper()
		if got != want {
			t.Fatalf("status %d want %d: %s", got, want, body)
		}
	}
	status, b := request("GET", "/api/users", nil, false)
	assertStatus(401, status, b)
	status, b = request("POST", "/api/login", map[string]string{"username": c.Admin.Username, "password": c.Admin.Password}, false)
	assertStatus(200, status, b)
	var owner Principal
	if e = json.Unmarshal(b, &owner); e != nil {
		t.Fatal(e)
	}
	csrf = owner.CSRF
	ownerCookie, ownerCSRF := cookie, csrf
	status, b = request("POST", "/api/users", map[string]string{"username": "reader", "password": strings.Repeat("Reader12", 5)}, false)
	assertStatus(403, status, b)
	status, b = request("POST", "/api/users", map[string]string{"username": "reader", "password": strings.Repeat("Reader12", 5)}, true)
	assertStatus(200, status, b)
	var created map[string]string
	_ = json.Unmarshal(b, &created)
	userID := created["id"]
	v := Server{Name: "Local test", QueryAddress: fakeQuery(t), VoiceAddress: "127.0.0.1:9987", ServerID: 1, Username: "serveradmin", Password: "some pa\\ss|word"}
	status, b = request("POST", "/api/servers", v, true)
	assertStatus(200, status, b)
	_ = json.Unmarshal(b, &created)
	serverID := created["id"]
	status, b = request("POST", "/api/servers/"+serverID+"/test", map[string]any{}, true)
	assertStatus(200, status, b)
	status, b = request("GET", "/api/servers", nil, false)
	assertStatus(200, status, b)
	if bytes.Contains(b, []byte("some pa")) || bytes.Contains(b, []byte(`"query_password"`)) {
		t.Fatal("credential disclosed")
	}
	var encrypted string
	if e = a.Store.DB.QueryRow("SELECT query_password FROM servers WHERE id=?", serverID).Scan(&encrypted); e != nil {
		t.Fatal(e)
	}
	if strings.Contains(encrypted, v.Password) {
		t.Fatal("stored plaintext credential")
	}
	plain, e := a.Store.Decrypt(encrypted)
	if e != nil || plain != v.Password {
		t.Fatal("credential roundtrip failed")
	}
	status, b = request("POST", "/api/bindings", Binding{UserID: userID, RoleID: "viewer", ServerID: serverID, ChannelID: 1}, true)
	assertStatus(200, status, b)
	status, b = request("POST", "/api/login", map[string]string{"username": "reader", "password": strings.Repeat("Reader12", 5)}, false)
	assertStatus(200, status, b)
	var reader Principal
	_ = json.Unmarshal(b, &reader)
	csrf = reader.CSRF
	status, b = request("GET", "/api/servers", nil, false)
	assertStatus(200, status, b)
	if bytes.Contains(b, []byte(`"query_username"`)) || bytes.Contains(b, []byte(`"query_address"`)) {
		t.Fatal("Query connection details exposed to viewer")
	}
	status, b = request("GET", "/api/users", nil, false)
	assertStatus(403, status, b)
	status, b = request("POST", "/api/servers/"+serverID+"/commands/channellist", map[string]any{"params": map[string]string{}}, true)
	assertStatus(200, status, b)
	if !bytes.Contains(b, []byte("Room One")) || bytes.Contains(b, []byte("Room Two")) {
		t.Fatalf("scope filter failed: %s", b)
	}
	status, b = request("POST", "/api/servers/"+serverID+"/commands/channelinfo", map[string]any{"params": map[string]string{"cid": "2"}}, true)
	assertStatus(403, status, b)
	if _, e = a.Store.DB.Exec("DELETE FROM bindings WHERE user_id=?", userID); e != nil {
		t.Fatal(e)
	}
	status, b = request("POST", "/api/servers/"+serverID+"/commands/channellist", map[string]any{"params": map[string]string{}}, true)
	assertStatus(403, status, b)
	cookie, csrf = ownerCookie, ownerCSRF
	status, b = request("POST", "/api/logout", map[string]any{}, true)
	assertStatus(200, status, b)
	cookie = ownerCookie
	status, b = request("GET", "/api/me", nil, false)
	assertStatus(401, status, b)
	grants, e := a.Store.Grants(context.Background(), "owner")
	if e != nil || !allowed(grants, "connections.manage", "", 0) {
		t.Fatal("owner role unavailable")
	}
}
