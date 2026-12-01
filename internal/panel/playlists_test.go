package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestPlaylistOwnershipRevisionsAndOrdering(t *testing.T) {
	c, _, e := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if e != nil {
		t.Fatal(e)
	}
	a, e := NewApp(c, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	session := httptest.NewRecorder()
	principal, e := a.newSession(session, httptest.NewRequest("POST", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if e != nil {
		t.Fatal(e)
	}
	cookie := session.Result().Cookies()[0]
	call := func(method, path string, body any, csrf bool) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/json")
		if csrf {
			r.Header.Set("X-CSRF-Token", principal.CSRF)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
	w := call("POST", "/api/music/playlists", map[string]string{"name": "电台"}, false)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	w = call("POST", "/api/music/playlists", map[string]string{"name": "电台"}, true)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	json.Unmarshal(w.Body.Bytes(), &created)
	path := "/api/music/playlists/" + created.ID
	var revision int64 = 1
	mutate := func(method, suffix string, data any) {
		t.Helper()
		w = call(method, path+suffix, map[string]any{"revision": revision, "data": data}, true)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		revision++
	}
	for _, id := range []string{"1", "2", "3"} {
		mutate("POST", "/tracks", map[string]any{"reference": map[string]string{"provider": "kuwo", "id": id}, "title": id})
	}
	read := func() []playlistTrack {
		t.Helper()
		w = call("GET", path, nil, false)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var data struct {
			Playlist playlist        `json:"playlist"`
			Tracks   []playlistTrack `json:"tracks"`
		}
		if e = json.Unmarshal(w.Body.Bytes(), &data); e != nil {
			t.Fatal(e)
		}
		if data.Playlist.Revision != revision {
			t.Fatal("revision", data.Playlist.Revision, revision)
		}
		for i, item := range data.Tracks {
			if item.Position != i {
				t.Fatal("noncontiguous order", data.Tracks)
			}
		}
		return data.Tracks
	}
	tracks := read()
	mutate("PUT", "/tracks/"+tracks[2].ID+"/position", map[string]int{"position": 0})
	tracks = read()
	if tracks[0].Track.Title != "3" || tracks[1].Track.Title != "1" {
		t.Fatal(tracks)
	}
	mutate("PUT", "/tracks/"+tracks[0].ID+"/position", map[string]int{"position": 2})
	tracks = read()
	if tracks[2].Track.Title != "3" {
		t.Fatal(tracks)
	}
	w = call("PATCH", path, map[string]any{"revision": 1, "data": map[string]string{"name": "stale"}}, true)
	if w.Code != 409 {
		t.Fatal(w.Code)
	}
	w = call("PUT", path+"/tracks/"+tracks[0].ID+"/position", map[string]any{"revision": revision, "data": map[string]int{"position": 99}}, true)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	read()
	if _, e = a.Store.DB.Exec(`UPDATE music_playlist_tracks SET track=json_set(track,'$.duration_ms',CASE json_extract(track,'$.title') WHEN '1' THEN 60000 WHEN '2' THEN 180000 ELSE 0 END),added_at=CASE json_extract(track,'$.title') WHEN '1' THEN 20 WHEN '2' THEN 10 ELSE 30 END WHERE playlist_id=?`, created.ID); e != nil { t.Fatal(e) }
	for _, check := range []struct{ sort, want string }{{"duration_desc", "213"}, {"duration_asc", "123"}, {"added_asc", "213"}, {"added_desc", "312"}} {
		mutate("PUT", "/order", map[string]string{"sort": check.sort})
		tracks = read()
		if got := tracks[0].Track.Title+tracks[1].Track.Title+tracks[2].Track.Title; got != check.want { t.Fatalf("%s: %s", check.sort, got) }
	}
	w = call("PUT", path+"/order", map[string]any{"revision": revision, "data": map[string]string{"sort": "invalid"}}, true)
	if w.Code != 400 { t.Fatal("invalid sort accepted", w.Code) }
	read()
	mutate("DELETE", "/tracks/"+tracks[1].ID, nil)
	if len(read()) != 2 {
		t.Fatal("remove failed")
	}
	_, e = a.Store.DB.Exec(`INSERT INTO users(id,username,created_at) VALUES('other','other',0); UPDATE music_playlists SET user_id='other' WHERE id=?`, created.ID)
	if e != nil {
		t.Fatal(e)
	}
	w = call("PUT", path+"/order", map[string]any{"revision": revision, "data": map[string]string{"sort": "added_asc"}}, true)
	if w.Code != 404 { t.Fatal("foreign playlist sorted", w.Code) }
	for _, method := range []string{"GET", "PATCH", "DELETE"} {
		w = call(method, path, map[string]any{"revision": revision, "data": map[string]string{"name": "stolen"}}, true)
		if w.Code != 404 {
			t.Fatal("ownership", method, w.Code)
		}
	}
	_, e = a.Store.DB.Exec(`UPDATE music_playlists SET user_id='owner' WHERE id=?`, created.ID)
	if e != nil {
		t.Fatal(e)
	}
	mutate("DELETE", "", nil)
	var n int
	a.Store.DB.QueryRow(`SELECT count(*) FROM music_playlist_tracks WHERE playlist_id=?`, created.ID).Scan(&n)
	if n != 0 {
		t.Fatal("orphan tracks", n)
	}
}
