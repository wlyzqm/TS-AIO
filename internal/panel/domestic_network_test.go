package panel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	"ts-aio/internal/musicnet"
)

func TestDomesticNetworkAuthorizationAndPersistence(t *testing.T) {
	config, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewApp(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { app.Close() }()
	login := httptest.NewRecorder()
	principal, err := app.newSession(login, httptest.NewRequest("GET", "/", nil), User{ID: "owner", Username: config.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := login.Result().Cookies()[0]
	call := func(method, path string, value any, session *http.Cookie, csrf string, expected int) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(value)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		if session != nil {
			r.AddCookie(session)
		}
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != expected {
			t.Fatalf("%s %s: status=%d body=%s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	path := "/api/music/domestic-network"
	call("GET", path, nil, nil, "", 401)
	call("PUT", path, musicnet.DefaultConfig(), cookie, "", 403)
	// Disabled settings persist coordinates without opening any SSH connection.
	saved := musicnet.Config{Mode: "manual", Host: "192.0.2.1", User: "music", Port: 12121, IdentityFile: "/nonexistent/test-key"}
	call("PUT", path, saved, cookie, principal.CSRF, 200)
	if got := app.DomesticNetwork.Config(); !reflect.DeepEqual(got, saved) {
		t.Fatal("saved configuration did not apply", got)
	}
	call("PUT", path, musicnet.Config{Enabled: true, Mode: "manual", Host: "bad host", Port: 22}, cookie, principal.CSRF, 400)
	call("POST", path+"/test", saved, cookie, "", 403)
	call("POST", path+"/reconnect", nil, cookie, "", 403)
	call("POST", path+"/reconnect", nil, cookie, principal.CSRF, 200)
	app.Close()
	app, err = NewApp(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := call("GET", path, nil, cookie, "", 200)
	var response struct {
		Config musicnet.Config `json:"config"`
		Status musicnet.Status `json:"status"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &response); err != nil || !reflect.DeepEqual(response.Config, saved) || response.Status.State != "disabled" {
		t.Fatalf("configuration restore failed: %s %v", w.Body.String(), err)
	}
	_, err = app.Store.DB.Exec(`INSERT INTO users(id,username,created_at) VALUES('network-reader','network-reader',0); INSERT INTO bindings VALUES('network-reader','network-reader','viewer','',0)`)
	if err != nil {
		t.Fatal(err)
	}
	login = httptest.NewRecorder()
	reader, err := app.newSession(login, httptest.NewRequest("GET", "/", nil), User{ID: "network-reader", Username: "network-reader"})
	if err != nil {
		t.Fatal(err)
	}
	readerCookie := login.Result().Cookies()[0]
	call("GET", path, nil, readerCookie, "", 403)
	call("GET", "/api/music/ssh-hosts", nil, readerCookie, "", 403)
	call("PUT", path, saved, readerCookie, reader.CSRF, 403)
	call("POST", path+"/test", saved, readerCookie, reader.CSRF, 403)
	call("POST", path+"/reconnect", nil, readerCookie, reader.CSRF, 403)
}
