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

func TestIdentityManagementScope(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var writes atomic.Int64
	var online atomic.Bool
	address := fakeQuery(t, func(cmd string, params map[string]string) (string, bool) {
		switch cmd {
		case "clientlist":
			if online.Load() {
				return "clid=7 cid=1 client_database_id=11 client_type=0\n\r", true
			}
			return "", true
		case "clientdbdelete":
			writes.Add(1)
			if len(params) != 1 || params["cldbid"] != "11" {
				t.Error("identity check fields leaked to native command", params)
			}
			return "", true
		case "clientedit":
			writes.Add(1)
			return "", true
		case "clientdblist":
			if params["duration"] != "100" || params["start"] != "0" {
				t.Error("missing bounded defaults", params)
			}
			return "cldbid=11 client_nickname=Alice\n\r", true
		case "clientdbinfo":
			return "client_database_id=11 client_nickname=Alice client_unique_identifier=aliceUID client_description=Hello\n\r", true
		case "clientdbedit":
			writes.Add(1)
			if _, present := params["client_description"]; !present {
				t.Error("clearing description lost empty parameter")
			}
			return "", true
		}
		return "", false
	})
	if _, err = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Store.DB.Exec(`UPDATE roles SET capabilities='["clients.read","clients.manage"]' WHERE id='owner'`); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Store.DB.Exec("UPDATE bindings SET server_id='local',channel_id=1 WHERE user_id='owner'"); err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	principal, err := a.newSession(out, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := out.Result().Cookies()[0]
	call := func(path string, params map[string]string, want int) string {
		t.Helper()
		method := "GET"
		var body []byte
		if params != nil {
			method = "POST"
			body, _ = json.Marshal(map[string]any{"params": params})
		}
		req := httptest.NewRequest(method, "/api/servers/local/"+path, bytes.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", principal.CSRF)
		w := httptest.NewRecorder()
		before := writes.Load()
		a.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d %s", path, w.Code, want, w.Body.String())
		}
		if want != 200 && writes.Load() != before {
			t.Fatal("denied write reached TeamSpeak")
		}
		return w.Body.String()
	}
	for _, name := range []string{"clientdblist", "clientdbinfo", "clientdbedit", "clientdbdelete", "clientedit"} {
		call("commands/"+name, map[string]string{"cldbid": "11"}, 403)
	}
	if names := call("options/channels", nil, 200); !strings.Contains(names, "Room One") || strings.Contains(names, "Room Two") {
		t.Fatal("channel names crossed grant", names)
	}
	if _, err = a.Store.DB.Exec("UPDATE bindings SET channel_id=0 WHERE user_id='owner'"); err != nil {
		t.Fatal(err)
	}
	call("commands/clientdblist", map[string]string{}, 200)
	call("commands/clientdblist", map[string]string{"duration": "201"}, 400)
	call("commands/clientdblist", map[string]string{"start": "-1"}, 400)
	call("commands/clientdbinfo", map[string]string{"cldbid": "11"}, 200)
	call("commands/clientdbinfo", map[string]string{"cldbid": "-1"}, 400)
	call("commands/clientdbedit", map[string]string{"cldbid": "11"}, 400)
	call("commands/clientdbedit", map[string]string{"cldbid": "11", "client_description": strings.Repeat("中", 201)}, 400)
	call("commands/clientdbedit", map[string]string{"cldbid": "11", "client_description": "备注\n第二行 !！"}, 200)
	call("commands/clientdbedit", map[string]string{"cldbid": "11", "client_description": ""}, 200)
	call("commands/clientdbdelete", map[string]string{"cldbid": "11"}, 400)
	call("commands/clientdbdelete", map[string]string{"cldbid": "-1", "expected_uid": "aliceUID"}, 400)
	call("commands/clientdbdelete", map[string]string{"cldbid": "11", "expected_uid": "staleUID"}, 409)
	online.Store(true)
	call("commands/clientdbdelete", map[string]string{"cldbid": "11", "expected_uid": "aliceUID"}, 409)
	online.Store(false)
	call("commands/clientdbdelete", map[string]string{"cldbid": "11", "expected_uid": "aliceUID"}, 200)
	call("commands/clientedit", map[string]string{"clid": "7"}, 400)
	call("commands/clientedit", map[string]string{"clid": "7", "client_is_talker": "2"}, 400)
	call("commands/clientedit", map[string]string{"clid": "7", "client_is_talker": ""}, 400)
	call("commands/clientedit", map[string]string{"clid": "7", "client_description": ""}, 200)
	call("commands/clientedit", map[string]string{"clid": "7", "client_is_talker": "0"}, 200)
	if _, err = a.Store.DB.Exec(`UPDATE roles SET capabilities='["clients.read"]' WHERE id='owner'`); err != nil {
		t.Fatal(err)
	}
	call("commands/clientdbdelete", map[string]string{"cldbid": "11", "expected_uid": "aliceUID"}, 403)
	if writes.Load() != 5 {
		t.Fatal("expected edits, clear and one offline deletion", writes.Load())
	}
}
