package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"ts-aio/internal/music"
)

func TestBatchPlaylistsAndStartupSettings(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err = a.Store.DB.Exec(`INSERT INTO servers VALUES('local','Local','127.0.0.1:1','127.0.0.1:9987',1,'',''); INSERT INTO bots VALUES('bot','local','Bot',1,0,'','','')`); err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	principal, err := a.newSession(out, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any, code int) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(data))
		r.AddCookie(out.Result().Cookies()[0])
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", principal.CSRF)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	tracks := []music.Track{{Reference: music.Reference{Provider: "kuwo", ID: "1"}, Title: "第一首"}, {Reference: music.Reference{Provider: "kuwo", ID: "2"}, Title: "第二首"}}
	w := call("POST", "/api/music/playlists", map[string]any{"name": "启动歌单", "tracks": tracks}, 200)
	var created struct{ ID string }
	if err = json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	path := "/api/music/playlists/" + created.ID
	call("POST", path+"/tracks", map[string]any{"revision": 1, "data": tracks}, 200)
	// The batch is atomic: a bad second track cannot append the valid first one.
	bad := append([]music.Track{}, tracks...)
	bad[1].Reference.Provider = "unknown"
	call("POST", path+"/tracks", map[string]any{"revision": 2, "data": bad}, 400)
	var list struct {
		Playlist playlist
		Tracks   []playlistTrack
	}
	w = call("GET", path, nil, 200)
	if err = json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Playlist.Total != 4 || list.Playlist.Revision != 2 || list.Tracks[2].Track.Title != "第一首" {
		t.Fatal("batch ordering/rollback", list)
	}
	call("POST", "/api/bots/bot/queue", map[string]any{"tracks": bad}, 400)
	call("POST", "/api/bots/bot/queue", map[string]any{"tracks": []music.Track{}}, 400)
	call("POST", "/api/bots/bot/queue", map[string]any{"tracks": tracks, "track": tracks[0]}, 400)
	// Valid batch passes validation and reaches the ordinary channel check.
	call("POST", "/api/bots/bot/queue", map[string]any{"tracks": tracks}, 502)
	settingsPath := "/api/bots/bot/playback-settings"
	settings := map[string]any{"preload_count": 3, "hide_nickname_status": true, "hide_description": true, "hide_avatar": true, "startup_playlist_id": created.ID, "startup_mode": "repeat_all", "auto_start": true}
	call("PUT", settingsPath, settings, 200)
	var cfg struct {
		music.PlaybackSettings
		AutoStart bool `json:"auto_start"`
	}
	w = call("GET", settingsPath, nil, 200)
	if err = json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.HideAvatar || !cfg.HideDescription || !cfg.HideNicknameStatus || !cfg.AutoStart || cfg.StartupPlaylistName != "启动歌单" {
		t.Fatal(cfg)
	}
	settings["startup_playlist_id"] = "missing"
	call("PUT", settingsPath, settings, 404)
	if _, err = a.Store.DB.Exec(`INSERT INTO users(id,username,created_at) VALUES('other','other',0);INSERT INTO music_playlists(id,user_id,name,description,source_url,updated_at) VALUES('foreign','other','Other','','',0)`); err != nil {
		t.Fatal(err)
	}
	settings["startup_playlist_id"] = "foreign"
	call("PUT", settingsPath, settings, 404)
	settings["startup_playlist_id"] = ""
	settings["startup_mode"] = "invalid"
	call("PUT", settingsPath, settings, 400)
	// Stored legacy settings retain the previous visible defaults.
	if _, err = a.Store.DB.Exec(`UPDATE bot_playback_settings SET settings='{"preload_count":2}' WHERE bot_id='bot'`); err != nil {
		t.Fatal(err)
	}
	legacy, err := a.playbackSettings(t.Context(), "bot")
	if err != nil || legacy.HideAvatar || legacy.HideDescription || legacy.HideNicknameStatus || legacy.CrossfadeSeconds != 5 {
		t.Fatal(legacy, err)
	}
	// All ten radio candidates remain selectable and another user's search is isolated.
	stations := make([]music.RadioStation, 12)
	for i := range stations {
		stations[i] = music.RadioStation{ID: string(rune('a' + i)), Name: "电台"}
	}
	key := radioChoiceKey{bot: "bot", uid: "owner", channel: 1}
	a.rememberRadios(key, stations)
	if _, err = a.pickRadio(radioChoiceKey{bot: "bot", uid: "other", channel: 1}, 10); err == nil {
		t.Fatal("foreign radio choice")
	}
	if track, err := a.pickRadio(key, 10); err != nil || track.Reference.ID != "j" {
		t.Fatal(track, err)
	}
}
