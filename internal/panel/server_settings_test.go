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

func TestServerSettingsScopeAndValues(t *testing.T) {
	row := parseQueryRow(`virtualserver_name=Hello\sWorld virtualserver_name_phonetic virtualserver_hostmessage=`)
	if row["virtualserver_name"] != "Hello World" {
		t.Fatal("escaped name lost")
	}
	for _, key := range []string{"virtualserver_name_phonetic", "virtualserver_hostmessage"} {
		if value, present := row[key]; !present || value != "" {
			t.Fatal("empty setting discarded", key)
		}
	}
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
		case "serverinfo":
			return "virtualserver_name=Original virtualserver_max_upload_total_bandwidth=18446744073709551615\n\r", true
		case "servergrouplist":
			return "sgid=6 name=Guest type=1|sgid=2 name=Query type=2\n\r", true
		case "channelgrouplist":
			return "cgid=9 name=Guest type=1|cgid=3 name=Template type=0\n\r", true
		case "serveredit":
			writes.Add(1)
			if v, ok := params["virtualserver_max_upload_total_bandwidth"]; ok && v != "18446744073709551615" {
				t.Error("uint64 value lost precision", v)
			}
			if _, ok := params["virtualserver_password"]; ok && len(params) != 1 {
				t.Error("password-only change included unrelated fields")
			}
			return "", true
		}
		return "", false
	})
	if _, err = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Store.DB.Exec(`UPDATE roles SET capabilities='["servers.manage"]' WHERE id='owner'`); err != nil {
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
		r := httptest.NewRequest(method, "/api/servers/local/"+path, bytes.NewReader(body))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", principal.CSRF)
		w := httptest.NewRecorder()
		before := writes.Load()
		a.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d want %d: %s", path, w.Code, want, w.Body.String())
		}
		if want != 200 && writes.Load() != before {
			t.Fatal("denied write reached TS")
		}
		return w.Body.String()
	}
	call("commands/serveredit", map[string]string{"virtualserver_name": "New"}, 403)
	call("commands/serverinfo", map[string]string{}, 403)
	if _, err = a.Store.DB.Exec("UPDATE bindings SET channel_id=0 WHERE user_id='owner'"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call("commands/serverinfo", map[string]string{}, 200), "Original") {
		t.Fatal("manage-only role could not load current settings")
	}
	for _, kind := range []string{"servergroups", "channelgroups"} {
		if text := call("options/"+kind, nil, 200); strings.Contains(text, "Query") || strings.Contains(text, "Template") {
			t.Fatal("instance groups exposed", text)
		}
	}
	call("commands/serveredit", map[string]string{"virtualserver_default_server_group": "2"}, 403)
	call("commands/serveredit", map[string]string{"virtualserver_default_channel_admin_group": "3"}, 403)
	call("commands/serveredit", map[string]string{"virtualserver_default_server_group": "6", "virtualserver_default_channel_admin_group": "9"}, 200)
	call("commands/serveredit", map[string]string{"virtualserver_max_upload_total_bandwidth": "18446744073709551615"}, 200)
	call("commands/serveredit", map[string]string{"virtualserver_password": ""}, 200)
	call("commands/serveredit", map[string]string{"virtualserver_priority_speaker_dimm_modificator": "-18.0000", "virtualserver_hostmessage_mode": "2"}, 200)
	for _, params := range []map[string]string{
		{}, {"virtualserver_port": "9988"}, {"virtualserver_name": ""}, {"virtualserver_name": strings.Repeat("字", 65)},
		{"virtualserver_max_upload_total_bandwidth": "18446744073709551616"}, {"virtualserver_maxclients": "1.5"}, {"virtualserver_reserved_slots": "-1"},
		{"virtualserver_priority_speaker_dimm_modificator": "NaN"}, {"virtualserver_priority_speaker_dimm_modificator": "Inf"},
		{"virtualserver_autostart": "2"}, {"virtualserver_codec_encryption_mode": "3"}, {"virtualserver_hostbanner_mode": "invalid"},
		{"virtualserver_hostmessage": strings.Repeat("字", 201)}, {"virtualserver_welcomemessage": strings.Repeat("字", 342)},
	} {
		call("commands/serveredit", params, 400)
	}
}
