package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestAccessCredentials(t *testing.T) {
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
		case "servergrouplist":
			return "sgid=6 name=Members type=1|sgid=2 name=Query type=2\n\r", true
		case "channelgrouplist":
			return "cgid=8 name=Guest type=1|cgid=3 name=Template type=0\n\r", true
		case "servertemppasswordadd":
			for _, key := range []string{"desc", "tcpw"} {
				if _, ok := params[key]; !ok {
					t.Error("native empty parameter omitted", key)
				}
			}
			if params["duration"] != "3600" || params["pw"] != "test !！" {
				t.Error("temporary password parameters changed", params)
			}
			writes.Add(1)
			return "", true
		case "servertemppassworddel":
			if params["pw"] != "test !！" {
				t.Error("wrong password")
			}
			writes.Add(1)
			return "", true
		case "tokenadd":
			writes.Add(1)
			return "token=disposable\n\r", true
		case "tokendelete":
			writes.Add(1)
			return "", true
		}
		return "", false
	})
	if _, err = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address); err != nil {
		t.Fatal(err)
	}
	grant := func(cap string, channel int) {
		t.Helper()
		if _, err = a.Store.DB.Exec("UPDATE roles SET capabilities=? WHERE id='owner'", cap); err != nil {
			t.Fatal(err)
		}
		if _, err = a.Store.DB.Exec("UPDATE bindings SET server_id='local',channel_id=? WHERE user_id='owner'", channel); err != nil {
			t.Fatal(err)
		}
	}
	grant(`["access.manage"]`, 1)
	w := httptest.NewRecorder()
	p, err := a.newSession(w, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := w.Result().Cookies()[0]
	call := func(name string, params map[string]string, want int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"params": params})
		req := httptest.NewRequest("POST", "/api/servers/local/commands/"+name, bytes.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", p.CSRF)
		w := httptest.NewRecorder()
		before := writes.Load()
		a.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d want %d %s", name, w.Code, want, w.Body.String())
		}
		if want != 200 && writes.Load() != before {
			t.Fatal("denied credential write reached TS")
		}
	}
	temp := map[string]string{"pw": "test !！", "duration": "3600", "tcid": "0"}
	call("servertemppasswordadd", temp, 403)
	grant(`["access.read"]`, 0)
	call("servertemppasswordadd", temp, 403)
	call("tokenlist", map[string]string{}, 403)
	grant(`["access.manage"]`, 0)
	call("servertemppasswordadd", temp, 200)
	call("servertemppassworddel", map[string]string{"pw": "test !！"}, 200)
	for _, duration := range []string{"0", "-1", "1.5", "2147483648"} {
		call("servertemppasswordadd", map[string]string{"pw": "test", "duration": duration, "tcid": "0"}, 400)
	}
	call("servertemppasswordadd", map[string]string{"pw": "test", "duration": "3600", "tcid": "-1"}, 400)
	call("tokenadd", map[string]string{"tokentype": "0", "tokenid1": "6", "tokenid2": "0"}, 200)
	call("tokenadd", map[string]string{"tokentype": "1", "tokenid1": "8", "tokenid2": "1"}, 200)
	call("tokendelete", map[string]string{"token": "disposable"}, 200)
	call("tokenadd", map[string]string{"tokentype": "0", "tokenid1": "2", "tokenid2": "0"}, 403)
	call("tokenadd", map[string]string{"tokentype": "1", "tokenid1": "3", "tokenid2": "1"}, 403)
	call("tokenadd", map[string]string{"tokentype": "0", "tokenid1": "6", "tokenid2": "1"}, 400)
	call("tokenadd", map[string]string{"tokentype": "1", "tokenid1": "8", "tokenid2": "0"}, 400)
	call("tokenadd", map[string]string{"tokentype": "2", "tokenid1": "6", "tokenid2": "0"}, 400)
	if writes.Load() != 5 {
		t.Fatal("expected five valid credential writes", writes.Load())
	}
}
