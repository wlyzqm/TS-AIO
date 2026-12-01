package panel

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSourceAccountsAuthorizationAndEncryptedPersistence(t *testing.T) {
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if a != nil {
			a.Close()
		}
	}()
	recorder := httptest.NewRecorder()
	principal, err := a.newSession(recorder, httptest.NewRequest("POST", "/", nil), User{ID: "owner", Username: c.Admin.Username})
	if err != nil {
		t.Fatal(err)
	}
	cookie := recorder.Result().Cookies()[0]
	call := func(method, path string, auth, csrf bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewBufferString(`{}`))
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
	if w := call("GET", "/api/music/accounts", false, false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := call("POST", "/api/music/accounts/bilibili/qr", true, false); w.Code != 403 {
		t.Fatal("QR generation missing CSRF guard", w.Code)
	}
	if w := call("POST", "/api/music/accounts/unknown/qr", true, true); w.Code != 400 {
		t.Fatal(w.Code)
	}
	for _, removed := range []struct {
		method, path string
		status       int
	}{
		{"POST", "/api/music/accounts/netease/qr", 400},
		{"POST", "/api/music/accounts/netease/cookie", 404},
		{"DELETE", "/api/music/accounts/netease", 400},
	} {
		if w := call(removed.method, removed.path, true, true); w.Code != removed.status {
			t.Fatal("removed source API still available", removed.path, w.Code, w.Body.String())
		}
	}
	a.sourceAccounts.flows["other"] = &sourceLoginFlow{owner: "someone-else", provider: "bilibili", expires: time.Now().Add(time.Minute)}
	if w := call("POST", "/api/music/accounts/bilibili/qr/other", true, true); w.Code != 404 {
		t.Fatal("cross-user QR access", w.Code)
	}
	a.sourceAccounts.flows["old"] = &sourceLoginFlow{owner: "owner", provider: "bilibili", expires: time.Now().Add(-time.Second)}
	if w := call("POST", "/api/music/accounts/bilibili/qr/old", true, true); w.Code != 200 || !strings.Contains(w.Body.String(), "expired") {
		t.Fatal(w.Code, w.Body.String())
	}
	a.sourceAccounts.flows["fast"] = &sourceLoginFlow{owner: "owner", provider: "bilibili", expires: time.Now().Add(time.Minute), nextPoll: time.Now().Add(time.Minute)}
	if w := call("POST", "/api/music/accounts/bilibili/qr/fast", true, true); w.Code != 429 {
		t.Fatal("poll rate not limited", w.Code)
	}
	secret := `[{"Name":"SESSDATA","Value":"private-session-test"}]`
	sealed := a.Store.Encrypt(secret)
	if strings.Contains(sealed, "private-session-test") {
		t.Fatal("plaintext session")
	}
	if _, err = a.Store.DB.Exec("INSERT INTO music_accounts VALUES(?,?,?)", "bilibili", sealed, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	w := call("GET", "/api/music/accounts", true, false)
	var rows []struct {
		Provider  string `json:"provider"`
		Connected bool   `json:"connected"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != 3 || !rows[0].Connected || strings.Contains(w.Body.String(), "private-session") {
		t.Fatal("unsafe account status", w.Code, w.Body.String())
	}
	a.Close()
	a = nil
	a, err = NewApp(c, nil)
	if err != nil {
		t.Fatal("saved login did not restore", err)
	}
	if w = call("DELETE", "/api/music/accounts/bilibili", true, false); w.Code != 403 {
		t.Fatal("logout missing CSRF", w.Code)
	}
	if w = call("DELETE", "/api/music/accounts/bilibili", true, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var count int
	a.Store.DB.QueryRow("SELECT COUNT(*) FROM music_accounts").Scan(&count)
	if count != 0 {
		t.Fatal("logout did not delete credentials")
	}
	// A scoped music grant cannot manage shared platform credentials.
	if _, err = a.Store.DB.Exec(`UPDATE roles SET capabilities='["music.read"]'`); err != nil {
		t.Fatal(err)
	}
	if w = call("GET", "/api/music/accounts", true, false); w.Code != 403 {
		t.Fatal("music reader can manage platform accounts", w.Code)
	}
}
