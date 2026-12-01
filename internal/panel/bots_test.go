package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"ts-aio/internal/music"
)

func TestBotConfigurationAndNamedChannelScope(t *testing.T) {
	c, _, e := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if e != nil {
		t.Fatal(e)
	}
	a, e := NewApp(c, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	address := fakeQuery(t, func(cmd string, params map[string]string) (string, bool) {
		if cmd == "clientgetdbidfromuid" {
			if params["cluid"] == "" {
				t.Error("missing stable bot identity")
			}
			return "cldbid=21\n\r", true
		}
		if cmd == "clientaddperm" {
			if len(params) != 4 || params["cldbid"] != "21" || params["permsid"] != "b_client_modify_own_description" || params["permvalue"] != "1" || params["permskip"] != "0" {
				t.Error("unexpected bot permission grant", params)
			}
			return "", true
		}
		if cmd == "clientpermlist" {
			return "permsid=b_client_modify_own_description permvalue=1 permskip=0\n\r", true
		}
		if cmd == "servergrouplist" {
			return "sgid=6 name=Admin type=1|sgid=3 name=Template type=0|sgid=2 name=Query type=2\n\r", true
		}
		if cmd == "channelinfo" {
			return "channel_name=Room channel_codec=5\n\r", true
		}
		return "", false
	})
	_, e = a.Store.DB.Exec("INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','')", address)
	if e != nil {
		t.Fatal(e)
	}
	out := httptest.NewRecorder()
	principal, e := a.newSession(out, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if e != nil {
		t.Fatal(e)
	}
	cookie := out.Result().Cookies()[0]
	call := func(method, path string, value any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(value)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", principal.CSRF)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
	w := call("GET", "/api/servers/local/options/channels", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Room One") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = call("POST", "/api/bots", map[string]any{"server_id": "local", "name": "Lounge DJ", "channel_id": 1, "server_password": "test-secret", "auto_start": false})
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result map[string]string
	json.Unmarshal(w.Body.Bytes(), &result)
	namePath := "/api/bots/"+result["id"]+"/name"
	for _, invalid := range []string{"", "bad\nname", strings.Repeat("名", 31)} {
		if response := call("PATCH", namePath, map[string]string{"name": invalid}); response.Code != 400 { t.Fatal("invalid nickname accepted", response.Code) }
	}
	before, e := a.botConfig(t.Context(), result["id"])
	if e != nil { t.Fatal(e) }
	if response := call("PATCH", namePath, map[string]string{"name": "新昵称"}); response.Code != 200 { t.Fatal(response.Code, response.Body.String()) }
	after, e := a.botConfig(t.Context(), result["id"])
	if e != nil || after.Name != "新昵称" || after.Identity != before.Identity || after.ChannelID != before.ChannelID { t.Fatal("rename changed connection or identity", e) }
	w = call("GET", "/api/bots", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "test-secret") || strings.Contains(w.Body.String(), "identity") {
		t.Fatal("secrets in public bot configuration", w.Body.String())
	}
	w = call("GET", "/api/bots/"+result["id"]+"/playback", nil)
	if w.Code != 200 {
		t.Fatal("owner playback read", w.Code)
	}
	settingsPath := "/api/bots/" + result["id"] + "/playback-settings"
	checkSettings := func(want int) {
		t.Helper()
		response := call("GET", settingsPath, nil)
		var settings music.PlaybackSettings
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &settings) != nil || settings.PreloadCount != want {
			t.Fatal("playback settings read", response.Code, response.Body.String())
		}
	}
	checkSettings(3)
	for _, count := range []int{0, 5} {
		response := call("PUT", settingsPath, music.PlaybackSettings{PreloadCount: count})
		if response.Code != 200 {
			t.Fatal("playback settings save", response.Code, response.Body.String())
		}
		checkSettings(count)
	}
	for _, count := range []int{-1, 6} {
		if response := call("PUT", settingsPath, music.PlaybackSettings{PreloadCount: count}); response.Code != 400 {
			t.Fatal("invalid preload count accepted", count, response.Code)
		}
		checkSettings(5)
	}

	for _, seconds := range []int{0, 5, 12} {
		settings := music.PlaybackSettings{PreloadCount: 3, CrossfadeEnabled: true, CrossfadeSeconds: seconds}
		response := call("PUT", settingsPath, settings)
		if response.Code != 200 {
			t.Fatal("crossfade save", response.Code, response.Body.String())
		}
		var saved music.PlaybackSettings
		response = call("GET", settingsPath, nil)
		if json.Unmarshal(response.Body.Bytes(), &saved) != nil || saved != settings {
			t.Fatal("crossfade did not persist", saved)
		}
	}
	for _, seconds := range []int{-1, 13} {
		if response := call("PUT", settingsPath, music.PlaybackSettings{PreloadCount: 3, CrossfadeEnabled: true, CrossfadeSeconds: seconds}); response.Code != 400 {
			t.Fatal("invalid fade accepted", seconds, response.Code)
		}
	}
	w = call("GET", "/api/bots/"+result["id"]+"/preview", nil)
	if w.Code != 409 {
		t.Fatal("offline preview should fail before streaming", w.Code)
	}
	w = call("GET", "/api/bots/"+result["id"]+"/chat-permissions", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "Template") || strings.Contains(w.Body.String(), "Query") {
		t.Fatal("invalid chat group options", w.Body.String())
	}
	w = call("PUT", "/api/bots/"+result["id"]+"/chat-permissions", chatPolicy{ChatNotices: music.DefaultChatNotices(), RequestGroups: []string{"3"}})
	if w.Code != 400 {
		t.Fatal("template group authorized", w.Code)
	}
	w = call("PUT", "/api/bots/"+result["id"]+"/chat-permissions", chatPolicy{ChatNotices: music.DefaultChatNotices(), RequestGroups: []string{"6"}})
	if w.Code != 200 {
		t.Fatal("regular group denied", w.Body.String())
	}
	w = call("POST", "/api/bots/"+result["id"]+"/enable-description", map[string]string{"cldbid": "999", "permsid": "b_permission_modify_power_ignore"})
	if w.Code != 200 {
		t.Fatal("bot description permission", w.Code, w.Body.String())
	}
	if _, e = a.Store.DB.Exec("UPDATE bindings SET server_id='local',channel_id=1 WHERE user_id='owner'"); e != nil {
		t.Fatal(e)
	}
	w = call("POST", "/api/bots/"+result["id"]+"/enable-description", nil)
	if w.Code != 403 {
		t.Fatal("channel grant used for server-wide client permission", w.Code)
	}

	var secret string
	if e = a.Store.DB.QueryRow("SELECT server_password FROM bots WHERE id=?", result["id"]).Scan(&secret); e != nil || secret == "test-secret" {
		t.Fatal("password not encrypted", e)
	}
	_, e = a.Store.DB.Exec("UPDATE bindings SET server_id='local',channel_id=2 WHERE user_id='owner'")
	if e != nil {
		t.Fatal(e)
	}
	if response := call("PATCH", namePath, map[string]string{"name": "越权"}); response.Code != 403 { t.Fatal("out-of-scope rename", response.Code) }
	w = call("GET", "/api/bots", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "Lounge DJ") {
		t.Fatal("bot outside granted channel visible")
	}
	w = call("GET", "/api/bots/"+result["id"]+"/preview", nil)
	if w.Code != 403 {
		t.Fatal("out-of-channel preview allowed", w.Code)
	}
	previewRequest := httptest.NewRequest("GET", "/api/bots/"+result["id"]+"/preview", nil)
	w = httptest.NewRecorder()
	a.ServeHTTP(w, previewRequest)
	if w.Code != 401 {
		t.Fatal("anonymous preview allowed", w.Code)
	}
	previewRequest.AddCookie(cookie)
	previewRequest.Header.Set("Sec-Fetch-Site", "cross-site")
	w = httptest.NewRecorder()
	a.ServeHTTP(w, previewRequest)
	if w.Code != 403 {
		t.Fatal("cross-site preview allowed", w.Code)
	}
	for _, suffix := range []string{"/queue", "/playback", "/enable-description"} {
		w = call("POST", "/api/bots/"+result["id"]+suffix, map[string]string{"action": "next"})
		if w.Code != 403 {
			t.Fatal("out-of-channel playback", suffix, w.Code)
		}
	}
	for _, method := range []string{"GET", "PUT"} {
		if response := call(method, settingsPath, music.DefaultPlaybackSettings()); response.Code != 403 {
			t.Fatal("out-of-channel playback settings allowed", method, response.Code)
		}
	}
	w = call("DELETE", "/api/bots/"+result["id"], nil)
	if w.Code != 403 {
		t.Fatal("out-of-scope delete", w.Code)
	}
	w = call("GET", "/api/servers/local/options/channels", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "Room One") || !strings.Contains(w.Body.String(), "Room Two") {
		t.Fatal("channel picker scope bypass", w.Body.String())
	}
}
