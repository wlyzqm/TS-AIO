package panel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAppearancePreferencesIsolationAndPersistence(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { a.Close() }()
	if _, err = a.Store.DB.Exec(`INSERT INTO users(id,username,created_at) VALUES('personal','personal',0)`); err != nil {
		t.Fatal(err)
	}
	login := func(id string) (*http.Cookie, string) {
		t.Helper()
		w := httptest.NewRecorder()
		p, err := a.newSession(w, httptest.NewRequest("GET", "/", nil), User{ID: id, Username: id})
		if err != nil {
			t.Fatal(err)
		}
		return w.Result().Cookies()[0], p.CSRF
	}
	ownerCookie, ownerCSRF := login("owner")
	personalCookie, personalCSRF := login("personal")
	call := func(method string, body any, cookie *http.Cookie, csrf string, status int) appearanceResponse {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/api/me/appearance", bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s appearance: %d %s", method, w.Code, w.Body.String())
		}
		var result appearanceResponse
		if status == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	call("GET", nil, nil, "", 401)
	if result := call("GET", nil, personalCookie, "", 200); result.Appearance != nil {
		t.Fatal("new account should not have appearance preferences")
	}
	owner := appearancePreferences{Mode: "dark", Color: "#112233", Background: "forest"}
	personal := appearancePreferences{Mode: "light", Color: "#aabbcc", Background: "sand"}
	call("PUT", owner, ownerCookie, "", 403)
	call("PUT", owner, ownerCookie, ownerCSRF, 200)
	// An account with no grants can edit only its own personal preferences.
	call("PUT", personal, personalCookie, personalCSRF, 200)
	if result := call("GET", nil, ownerCookie, "", 200); !reflect.DeepEqual(result.Appearance, &owner) {
		t.Fatal("another account changed the owner's appearance", result)
	}
	for _, invalid := range []any{
		appearancePreferences{Mode: "automatic", Color: "#aabbcc", Background: "sand"},
		appearancePreferences{Mode: "light", Color: "red", Background: "sand"},
		appearancePreferences{Mode: "light", Color: "#aabbcc", Background: "unknown"},
		map[string]string{"mode": "dark", "color": "#ffffff", "background": "slate", "user_id": "owner"},
	} {
		call("PUT", invalid, personalCookie, personalCSRF, 400)
	}
	if result := call("GET", nil, personalCookie, "", 200); !reflect.DeepEqual(result.Appearance, &personal) {
		t.Fatal("invalid preferences changed saved values", result)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	a, err = NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := call("GET", nil, personalCookie, "", 200); !reflect.DeepEqual(result.Appearance, &personal) {
		t.Fatal("preferences did not survive restart", result)
	}
	if _, err = a.Store.DB.Exec("DELETE FROM users WHERE id='personal'"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = a.Store.DB.QueryRow("SELECT count(*) FROM user_preferences WHERE user_id='personal'").Scan(&count); err != nil || count != 0 {
		t.Fatal("deleted account retained personal preferences", count, err)
	}
}
