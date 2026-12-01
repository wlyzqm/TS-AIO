package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInstanceCredentialsAndTransferCommands(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var native atomic.Int64
	address := fakeQuery(t, func(cmd string, p map[string]string) (string, bool) {
		switch cmd {
		case "serverlist", "hostinfo", "instanceinfo":
			native.Add(1)
			return "value=1\n\r", true
		case "apikeylist":
			native.Add(1)
			if p["start"] != "0" || p["duration"] != "100" {
				t.Error("unbounded API key listing", p)
			}
			return "id=1 scope=read expires_at=0\n\r", true
		case "apikeyadd":
			native.Add(1)
			return "id=1 apikey=onlyOnCreation scope=read\n\r", true
		case "apikeydel":
			native.Add(1)
			if p["id"] != "1" {
				t.Error("wrong key id", p)
			}
			return "", true
		case "ftstop":
			native.Add(1)
			if len(p) != 2 || p["serverftfid"] != "6" || p["delete"] != "0" {
				t.Error("wrong native transfer parameters", p)
			}
			return "", true
		}
		return "", false
	})
	if _, err = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address); err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	principal, err := a.newSession(out, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := out.Result().Cookies()[0]
	call := func(cmd string, p map[string]string, want int) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"params": p})
		method, path := "POST", "/api/servers/local/commands/"+cmd
		if cmd == "catalog" {
			method, path = "GET", "/api/servers/local/commands"
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.AddCookie(cookie)
		r.Header.Set("X-CSRF-Token", principal.CSRF)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		before := native.Load()
		a.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d want %d %s", cmd, w.Code, want, w.Body.String())
		}
		if want != 200 && native.Load() != before {
			t.Fatal("denied request reached native query")
		}
		return w.Body.String()
	}
	grants := func(caps, sid string, cid int) {
		t.Helper()
		if _, err = a.Store.DB.Exec("UPDATE roles SET capabilities=? WHERE id='owner'", caps); err != nil {
			t.Fatal(err)
		}
		if _, err = a.Store.DB.Exec("UPDATE bindings SET server_id=?,channel_id=? WHERE user_id='owner'", sid, cid); err != nil {
			t.Fatal(err)
		}
	}
	for _, g := range []struct {
		caps, sid string
		cid       int
	}{
		{`["access.read","access.manage"]`, "", 0},
		{`["connections.manage"]`, "local", 0},
		{`["connections.manage"]`, "", 1},
	} {
		grants(g.caps, g.sid, g.cid)
		for _, cmd := range []string{"apikeylist", "apikeyadd", "apikeydel", "serverlist", "hostinfo", "instanceinfo"} {
			call(cmd, map[string]string{}, 403)
			if strings.Contains(call("catalog", nil, 200), `"name":"`+cmd+`"`) {
				t.Fatal("global command leaked into scoped catalog", cmd)
			}
		}
	}
	grants(`["connections.manage"]`, "", 0)
	call("serverlist", map[string]string{}, 200)
	call("instanceinfo", map[string]string{}, 200)
	call("hostinfo", map[string]string{}, 200)
	call("apikeylist", map[string]string{}, 200)
	call("apikeylist", map[string]string{"duration": "201"}, 400)
	call("apikeyadd", map[string]string{"scope": "root"}, 400)
	call("apikeyadd", map[string]string{"scope": "read", "lifetime": "-1"}, 400)
	call("apikeyadd", map[string]string{"scope": "read", "lifetime": "1", "cldbid": "1"}, 400)
	if !strings.Contains(call("apikeyadd", map[string]string{"scope": "read", "lifetime": "1"}, 200), "onlyOnCreation") {
		t.Fatal("creation secret missing")
	}
	call("apikeydel", map[string]string{"id": "0"}, 400)
	call("apikeydel", map[string]string{"id": "1"}, 200)
	grants(`["files.manage"]`, "local", 1)
	call("ftstop", map[string]string{"serverftfid": "6", "delete": "0"}, 403)
	grants(`["files.manage"]`, "local", 0)
	call("ftstop", map[string]string{"clientftfid": "6"}, 400)
	call("ftstop", map[string]string{"serverftfid": "6", "delete": "2"}, 400)
	call("ftstop", map[string]string{"serverftfid": "6", "delete": "0"}, 200)
}
