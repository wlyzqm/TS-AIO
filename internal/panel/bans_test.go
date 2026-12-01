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

func TestBanManagementScope(t *testing.T) {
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
	address := fakeQuery(t, func(name string, params map[string]string) (string, bool) {
		switch name {
		case "clientlist":
			return "clid=4 client_nickname=Alice client_type=0 client_unique_identifier=AliceUID|clid=5 client_nickname=Query client_type=1 client_unique_identifier=QueryUID\n\r", true
		case "clientinfo":
			return "client_unique_identifier=AliceUID cid=1\n\r", true
		case "banlist":
			if params["duration"] != "100" || params["start"] != "100" {
				t.Error("ban pagination not forwarded", params)
			}
			return "", true
		case "banclient":
			if params["clid"] != "4" || params["expected_uid"] != "" {
				t.Error("invalid native client parameters", params)
			}
			writes.Add(1)
			return "banid=7\n\r", true
		case "banadd", "bandel", "bandelall":
			writes.Add(1)
			return "", true
		}
		return "", false
	})
	if _, err = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address); err != nil {
		t.Fatal(err)
	}
	grant := func(caps string, channel int) {
		t.Helper()
		if _, err = a.Store.DB.Exec("UPDATE roles SET capabilities=? WHERE id='owner'", caps); err != nil {
			t.Fatal(err)
		}
		if _, err = a.Store.DB.Exec("UPDATE bindings SET server_id='local',channel_id=? WHERE user_id='owner'", channel); err != nil {
			t.Fatal(err)
		}
	}
	grant(`["access.read","access.manage"]`, 1)
	w := httptest.NewRecorder()
	p, err := a.newSession(w, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := w.Result().Cookies()[0]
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
		req.Header.Set("X-CSRF-Token", p.CSRF)
		w := httptest.NewRecorder()
		before := writes.Load()
		a.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d want %d %s", path, w.Code, want, w.Body.String())
		}
		if want != 200 && writes.Load() != before {
			t.Fatal("denied write reached TS")
		}
		return w.Body.String()
	}
	call("options/ban-targets", nil, 403)
	call("commands/bandelall", map[string]string{}, 403)
	grant(`["access.read"]`, 0)
	call("commands/banlist", map[string]string{"start": "100"}, 200)
	call("commands/bandelall", map[string]string{}, 403)
	grant(`["access.read","access.manage"]`, 0)
	rows := call("options/ban-targets", nil, 200)
	if !strings.Contains(rows, "AliceUID") || strings.Contains(rows, "QueryUID") {
		t.Fatal("invalid target options", rows)
	}
	call("commands/banclient", map[string]string{"clid": "4", "expected_uid": "StaleUID"}, 409)
	call("commands/banclient", map[string]string{"clid": "4", "expected_uid": "AliceUID", "time": "60"}, 200)
	call("commands/banadd", map[string]string{"uid": "AliceUID", "time": "60"}, 200)
	call("commands/bandel", map[string]string{"banid": "7"}, 200)
	call("commands/bandelall", map[string]string{}, 200)
	call("commands/banadd", map[string]string{}, 400)
	call("commands/banadd", map[string]string{"uid": "AliceUID", "time": "-1"}, 400)
	call("commands/bandel", map[string]string{"banid": "0"}, 400)
	call("commands/banlist", map[string]string{"duration": "201"}, 400)
	call("commands/banlist", map[string]string{"start": "-1"}, 400)
	if writes.Load() != 4 {
		t.Fatal("expected four valid writes", writes.Load())
	}
}
