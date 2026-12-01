package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersonalLibraryAuthorizationAndBound(t *testing.T) {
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
	r := httptest.NewRequest("POST", "/", nil)
	principal, e := a.newSession(session, r, User{ID: "owner", Username: c.Admin.Username})
	if e != nil {
		t.Fatal(e)
	}
	cookie := session.Result().Cookies()[0]
	call := func(method, path string, body any, auth, csrf bool) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		if auth {
			r.AddCookie(cookie)
		}
		if csrf {
			r.Header.Set("X-CSRF-Token", principal.CSRF)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
	track := map[string]any{"reference": map[string]string{"provider": "kuwo", "id": "123", "kind": "track"}, "title": "Example", "artists": []string{"Artist"}, "cover": "javascript:alert(1)"}
	if w := call("GET", "/api/music/library", nil, false, false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := call("PUT", "/api/music/library", track, true, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	for range 2 {
		if w := call("PUT", "/api/music/library", track, true, true); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := call("GET", "/api/music/library", nil, true, false)
	var list []map[string]any
	if e = json.Unmarshal(w.Body.Bytes(), &list); e != nil || len(list) != 1 || list[0]["cover"] != "" {
		t.Fatal(w.Body.String(), e)
	}
	// Fill to the explicit memory/response ceiling without network calls.
	_, e = a.Store.DB.Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<499) INSERT INTO music_library SELECT 'owner','kuwo',CAST(x+1000 AS TEXT),'{}',0 FROM n`)
	if e != nil {
		t.Fatal(e)
	}
	track["reference"].(map[string]string)["id"] = "999"
	if w = call("PUT", "/api/music/library", track, true, true); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("DELETE", "/api/music/library/kuwo/123", nil, true, true); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w = call("PUT", "/api/music/library", track, true, true); w.Code != 200 {
		t.Fatal(w.Code)
	}
	_, e = a.Store.DB.Exec("DELETE FROM bindings WHERE user_id='owner'")
	if e != nil {
		t.Fatal(e)
	}
	if w = call("GET", "/api/music/library", nil, true, false); w.Code != 403 {
		t.Fatal("revoked access accepted", w.Code)
	}
	if strings.Contains(w.Body.String(), "Example") {
		t.Fatal("library leaked after revocation")
	}
}
