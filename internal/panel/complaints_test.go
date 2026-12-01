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

func TestComplaintManagementScope(t *testing.T) {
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
			return "clid=2 client_database_id=25 client_nickname=Alice client_type=0|clid=3 client_database_id=99 client_nickname=Query client_type=1\n\r", true
		case "complainlist":
			return "tcldbid=25 tname=Alice fcldbid=10 fname=Bob message=Noise timestamp=1\n\r", true
		case "complainadd", "complaindel", "complaindelall":
			if params["tcldbid"] != "25" {
				t.Error("wrong target identity", params)
			}
			if name == "complainadd" && params["message"] != "原因 !！" {
				t.Error("complaint text changed", params)
			}
			if name == "complaindel" && params["fcldbid"] != "10" {
				t.Error("wrong author", params)
			}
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
	out := httptest.NewRecorder()
	p, err := a.newSession(out, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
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
		req.Header.Set("X-CSRF-Token", p.CSRF)
		w := httptest.NewRecorder()
		before := writes.Load()
		a.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d %s", path, w.Code, want, w.Body.String())
		}
		if want != 200 && writes.Load() != before {
			t.Fatal("denied write reached TS")
		}
		return w.Body.String()
	}
	call("options/complaint-targets", nil, 403)
	call("commands/complainlist", map[string]string{}, 403)
	call("commands/complainadd", map[string]string{"tcldbid": "25", "message": "原因 !！"}, 403)
	grant(`["access.read"]`, 0)
	call("commands/complainlist", map[string]string{}, 200)
	call("options/complaint-targets", nil, 403)
	call("commands/complaindelall", map[string]string{"tcldbid": "25"}, 403)
	grant(`["access.read","access.manage"]`, 0)
	rows := call("options/complaint-targets", nil, 200)
	if !strings.Contains(rows, `"value":"25"`) || strings.Contains(rows, "Query") {
		t.Fatal("target picker must use database identity and omit Query clients", rows)
	}
	call("commands/complainadd", map[string]string{"tcldbid": "25", "message": "原因 !！"}, 200)
	call("commands/complaindel", map[string]string{"tcldbid": "25", "fcldbid": "10"}, 200)
	call("commands/complaindelall", map[string]string{"tcldbid": "25"}, 200)
	call("commands/complaindel", map[string]string{"tcldbid": "25", "fcldbid": "0"}, 400)
	call("commands/complainadd", map[string]string{"tcldbid": "25|26", "message": "invalid"}, 400)
	call("commands/complainadd", map[string]string{"tcldbid": "25", "message": "invalid", "fcldbid": "10"}, 400)
	if writes.Load() != 3 {
		t.Fatal("expected three authorized writes", writes.Load())
	}
}
