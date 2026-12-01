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

func TestPermissionEditingScope(t *testing.T) {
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
	address := fakeQuery(t, func(cmd string, params map[string]string) (string, bool) {
		switch cmd {
		case "servergrouplist":
			return "sgid=6 name=Members type=1|sgid=2 name=Query type=2|sgid=3 name=Template type=0\n\r", true
		case "channelgrouplist":
			return "cgid=9 name=Guest type=1\n\r", true
		case "permissionlist":
			return "permid=21415 permname=i_client_talk_power permdesc=Talk\\spower\n\r", true
		case "clientdblist":
			if params["start"] == "200" {
				if params["duration"] != "200" {
					t.Error("unbounded identity page")
				}
				return "cldbid=211 client_nickname=Next\n\r", true
			}
			return "", true
		case "clientlist":
			return "clid=1 cid=1 client_database_id=11 client_nickname=Alice client_type=0|clid=2 cid=2 client_database_id=12 client_nickname=Bob client_type=0\n\r", true
		}
		if strings.HasSuffix(cmd, "permlist") {
			return "permsid=i_client_talk_power permvalue=10\n\r", true
		}
		if strings.HasSuffix(cmd, "addperm") || strings.HasSuffix(cmd, "delperm") || strings.HasSuffix(cmd, "groupcopy") || strings.HasSuffix(cmd, "groupdel") || strings.HasSuffix(cmd, "groupadd") || cmd == "setclientchannelgroup" {
			writes.Add(1)
			return "", true
		}
		return "", false
	})
	if _, err = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Store.DB.Exec(`UPDATE roles SET capabilities='["permissions.read","permissions.manage"]' WHERE id='owner'`); err != nil {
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
	call := func(path string, params map[string]string, want int) {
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
			t.Fatal("denied request reached Query write")
		}
		if path == "options/servergroups" && (strings.Contains(w.Body.String(), "Query") || strings.Contains(w.Body.String(), "Template")) {
			t.Fatal("instance groups leaked into scoped editor", w.Body.String())
		}
		if path == "options/identities?start=200" && !strings.Contains(w.Body.String(), "Next") {
			t.Fatal("identity page not forwarded", w.Body.String())
		}
		if path == "options/permissions" && !strings.Contains(w.Body.String(), `"value":"i_client_talk_power"`) {
			t.Fatal("real permissionlist field names not supported", w.Body.String())
		}
		if path == "options/identities?cid=1" && (!strings.Contains(w.Body.String(), "Alice") || strings.Contains(w.Body.String(), "Bob")) {
			t.Fatal("identity chooser crossed channel", w.Body.String())
		}
	}
	call("options/permissions", nil, 200)
	call("options/channelgroups", nil, 200)
	call("options/identities?cid=1", nil, 200)
	call("options/identities?cid=2", nil, 403)
	call("options/identities", nil, 403)
	for _, prefix := range []string{"channel", "channelclient"} {
		params := map[string]string{"cid": "1"}
		if prefix == "channelclient" {
			params["cldbid"] = "11"
		}
		call("commands/"+prefix+"permlist", params, 200)
		params["permsid"] = "i_client_talk_power"
		params["permvalue"] = "10"
		call("commands/"+prefix+"addperm", params, 200)
		params["cid"] = "2"
		call("commands/"+prefix+"addperm", params, 403)
		params["cid"] = "1"
		delete(params, "permvalue")
		call("commands/"+prefix+"delperm", params, 200)
	}
	call("commands/channeladdperm", map[string]string{"cid": "1", "permsid": "b_virtualserver_stop", "permvalue": "1"}, 403)
	call("commands/channelclientdelperm", map[string]string{"cid": "1", "cldbid": "11", "permsid": "i_permission_modify_power"}, 403)
	call("commands/clientaddperm", map[string]string{"cldbid": "11", "permsid": "i_client_talk_power", "permvalue": "10", "permskip": "0"}, 403)
	call("commands/setclientchannelgroup", map[string]string{"cid": "1", "cldbid": "11", "cgid": "9"}, 403)
	call("commands/setclientchannelgroup", map[string]string{"cid": "2", "cldbid": "11", "cgid": "9"}, 403)
	call("commands/servergroupdel", map[string]string{"sgid": "6", "force": "0"}, 403)
	if _, err = a.Store.DB.Exec("UPDATE bindings SET channel_id=0 WHERE user_id='owner'"); err != nil {
		t.Fatal(err)
	}
	call("options/servergroups", nil, 200)
	call("options/identities?start=200", nil, 200)
	call("options/identities?start=-1", nil, 400)
	call("commands/servergroupdel", map[string]string{"sgid": "6", "force": "0"}, 200)
	call("commands/servergroupdel", map[string]string{"sgid": "2", "force": "0"}, 403)
	call("commands/servergroupadd", map[string]string{"name": "Query", "type": "2"}, 403)
	call("commands/servergroupcopy", map[string]string{"ssgid": "2", "tsgid": "0", "name": "Copy", "type": "1"}, 403)
	call("commands/servergroupcopy", map[string]string{"ssgid": "6", "tsgid": "2", "name": "Copy", "type": "1"}, 403)
	call("commands/servergroupcopy", map[string]string{"ssgid": "6", "tsgid": "0", "name": "Copy", "type": "1"}, 200)
	if _, err = a.Store.DB.Exec(`UPDATE roles SET capabilities='["*"]' WHERE id='owner'`); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Store.DB.Exec("UPDATE bindings SET server_id='' WHERE user_id='owner'"); err != nil {
		t.Fatal(err)
	}
	call("commands/servergroupcopy", map[string]string{"ssgid": "2", "tsgid": "0", "name": "Copy", "type": "1"}, 200)
}
