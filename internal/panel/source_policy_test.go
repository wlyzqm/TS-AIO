package panel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"ts-aio/internal/music"
)

func TestSourcePolicyAuthorizationAndPersistence(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { a.Close() }()
	login := httptest.NewRecorder()
	principal, err := a.newSession(login, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := login.Result().Cookies()[0]
	call := func(method string, policy any, cookie *http.Cookie, csrf string, code int) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(policy)
		r := httptest.NewRequest(method, "/api/music/source-policy", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s source policy: %d %s", method, w.Code, w.Body.String())
		}
		return w
	}
	call("GET", nil, nil, "", 401)
	policy := music.SourcePolicy{SearchOrder: []string{"qq", "kuwo"}, SpotifyOrder: []string{"youtube", "kugou"}}
	call("PUT", policy, cookie, "", 403)
	call("PUT", music.SourcePolicy{SearchOrder: []string{"spotify"}}, cookie, principal.CSRF, 400)
	call("PUT", policy, cookie, principal.CSRF, 200)
	if !reflect.DeepEqual(a.Catalog().SourcePolicy(), policy) {
		t.Fatal("saved policy did not apply immediately")
	}
	a.Close()
	a, err = NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := call("GET", nil, cookie, "", 200)
	var restored music.SourcePolicy
	if err = json.Unmarshal(w.Body.Bytes(), &restored); err != nil || !reflect.DeepEqual(restored, policy) {
		t.Fatal("policy did not persist", w.Body.String(), err)
	}
	policy.SpotifyOrder = []string{}
	call("PUT", policy, cookie, principal.CSRF, 400)
	if !reflect.DeepEqual(a.Catalog().SourcePolicy(), restored) {
		t.Fatal("invalid empty Spotify order changed the saved configuration")
	}
	if _, err = a.Store.DB.Exec(`INSERT INTO users(id,username,created_at) VALUES('reader','reader',0); INSERT INTO bindings VALUES('reader','reader','viewer','',0)`); err != nil {
		t.Fatal(err)
	}
	login = httptest.NewRecorder()
	reader, err := a.newSession(login, httptest.NewRequest("GET", "/", nil), User{ID: "reader", Username: "reader"})
	if err != nil {
		t.Fatal(err)
	}
	readerCookie := login.Result().Cookies()[0]
	call("GET", nil, readerCookie, "", 200)
	call("PUT", policy, readerCookie, reader.CSRF, 403)
}

func TestRetiredSourceDataMigration(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	// Seed an old installation, then execute the one-time upgrade explicitly.
	_, err = s.DB.Exec(`DELETE FROM workspace_migrations;
INSERT INTO music_accounts VALUES('netease','retired-secret',0);
INSERT INTO music_library VALUES('owner','netease','1','{"reference":{"provider":"netease","id":"1"}}',0);
INSERT INTO music_library VALUES('owner','kuwo','2','{"reference":{"provider":"kuwo","id":"2"}}',0);
INSERT INTO music_playlists(id,user_id,name,source_url,updated_at) VALUES('mixed','owner','Mixed','https://music.163.com/playlist?id=1',0),('old','owner','Old','',0),('unrelated','owner','Unrelated empty list','',0);
INSERT INTO music_playlist_tracks(id,playlist_id,position,track) VALUES('a','mixed',0,'{"reference":{"provider":"netease","id":"1"}}'),('b','mixed',1,'{"reference":{"provider":"qq","id":"003joRpF3wA7e8"}}'),('c','old',0,'{"reference":{"provider":"netease","id":"3"}}');
INSERT INTO servers VALUES('server','Server','127.0.0.1:1','127.0.0.1:9987',1,'','');
INSERT INTO bots VALUES('bot','server','Bot',1,0,'','','');
INSERT INTO bots VALUES('other','server','Other',2,0,'','','');
INSERT INTO bot_playback_settings VALUES('bot','{"startup_playlist_id":"old","startup_playlist_name":"Old","preload_count":3}'),('other','{"startup_playlist_id":"unrelated","startup_playlist_name":"Unrelated empty list","preload_count":3}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.removeRetiredMusicSource(); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM music_accounts WHERE provider='netease'`,
		`SELECT count(*) FROM music_library WHERE provider='netease'`,
		`SELECT count(*) FROM music_playlist_tracks WHERE json_extract(track,'$.reference.provider')='netease'`,
		`SELECT count(*) FROM music_playlists WHERE source_url!=''`,
	} {
		var count int
		if err = s.DB.QueryRow(query).Scan(&count); err != nil || count != 0 {
			t.Fatal("retired data remained", query, count, err)
		}
	}
	var keptTracks, keptLists int
	s.DB.QueryRow("SELECT count(*) FROM music_playlist_tracks").Scan(&keptTracks)
	s.DB.QueryRow("SELECT count(*) FROM music_playlists").Scan(&keptLists)
	if keptTracks != 1 || keptLists != 3 {
		t.Fatal("migration removed unrelated tracks or user playlists", keptTracks, keptLists)
	}
	var settings, source string
	if err = s.DB.QueryRow("SELECT settings FROM bot_playback_settings WHERE bot_id='bot'").Scan(&settings); err != nil {
		t.Fatal(err)
	}
	var playback music.PlaybackSettings
	if err = json.Unmarshal([]byte(settings), &playback); err != nil || playback.StartupPlaylistID != "" || playback.PreloadCount != 3 {
		t.Fatal("empty retired startup playlist not cleared", settings, err)
	}
	if err = s.DB.QueryRow("SELECT source_url FROM music_playlists WHERE id='mixed'").Scan(&source); err != nil || source != "" {
		t.Fatal("retired remote playlist URL remained", source, err)
	}
	var position int
	if err = s.DB.QueryRow("SELECT position FROM music_playlist_tracks WHERE id='b'").Scan(&position); err != nil || position != 0 {
		t.Fatal("remaining playlist positions were not compacted", position, err)
	}
	if err = s.DB.QueryRow("SELECT json_extract(settings,'$.startup_playlist_id') FROM bot_playback_settings WHERE bot_id='other'").Scan(&source); err != nil || source != "unrelated" {
		t.Fatal("unrelated empty startup playlist was changed", source, err)
	}
	var revision int
	s.DB.QueryRow("SELECT revision FROM music_playlists WHERE id='mixed'").Scan(&revision)
	if err = s.removeRetiredMusicSource(); err != nil {
		t.Fatal(err)
	}
	var after int
	s.DB.QueryRow("SELECT revision FROM music_playlists WHERE id='mixed'").Scan(&after)
	if after != revision {
		t.Fatal("one-time migration ran again", revision, after)
	}
}
