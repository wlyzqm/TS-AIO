package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestIterationNetworkAndChannelGroups(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	addr := fakeQuery(t, func(cmd string, _ map[string]string) (string, bool) {
		switch cmd {
		case "servergrouplist":
			return "sgid=6 name=Admin type=1\n\r", true
		case "channelgrouplist":
			return "cgid=6 name=ChannelAdmin type=1|cgid=9 name=Template type=0\n\r", true
		case "messagelist", "channelclientpermlist":
			return "error id=1281 msg=database\\sempty\\sresult\\sset\n\r", true
		}
		return "", false
	})
	_, err = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','');INSERT INTO bots VALUES('bot','local','Bot',1,0,'','','')", addr)
	if err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	principal, err := a.newSession(out, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := out.Result().Cookies()[0]
	call := func(method, path string, value any, want int) string {
		t.Helper()
		raw, _ := json.Marshal(value)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.AddCookie(cookie)
		r.Header.Set("X-CSRF-Token", principal.CSRF)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %d: %s", path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	body := call("GET", "/api/bots/bot/chat-permissions", nil, 200)
	if !strings.Contains(body, "channel:6") || strings.Contains(body, "channel:9") {
		t.Fatal(body)
	}
	call("PUT", "/api/bots/bot/chat-permissions", map[string]any{"request_groups": []string{"channel:6"}, "control_groups": []string{"6"}, "allow_play_now": true, "welcome_mode": "off"}, 200)
	if chatGroupAllowed(chatPolicy{RequestGroups: []string{"channel:6"}}, []string{"6"}, "music.request") {
		t.Fatal("channel/server id collision")
	}
	call("PUT", "/api/bots/bot/chat-permissions", map[string]any{"request_groups": []string{"channel:9"}, "welcome_mode": "off"}, 400)
	call("POST", "/api/servers/local/commands/messagelist", map[string]any{"params": map[string]string{}}, 200)
	call("POST", "/api/servers/local/commands/channelclientpermlist", map[string]any{"params": map[string]string{"cid": "1", "cldbid": "1"}}, 200)
	call("PUT", "/api/music/network", map[string]string{"proxy": "socks5://user:secret@127.0.0.1:1080"}, 200)
	body = call("GET", "/api/music/network", nil, 200)
	if strings.Contains(body, "secret") || !strings.Contains(body, "has_password\":true") {
		t.Fatal("proxy credentials exposed", body)
	}
	var saved string
	if err = a.Store.DB.QueryRow("SELECT proxy FROM music_network WHERE id=1").Scan(&saved); err != nil || strings.Contains(saved, "secret") {
		t.Fatal("plaintext proxy stored", err)
	}
	call("PUT", "/api/music/network", map[string]string{"proxy": "http://host:123/path"}, 400)
	if _, err = a.Store.DB.Exec("UPDATE bindings SET server_id='local',channel_id=1 WHERE user_id='owner'"); err != nil {
		t.Fatal(err)
	}
	call("PUT", "/api/music/network", map[string]string{"proxy": "direct"}, 403)
}
