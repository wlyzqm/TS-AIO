package panel

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestOIDCVerifiedIdentity(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	var issuer string
	var mu sync.Mutex
	type authorization struct{ nonce, challenge string }
	codes := map[string]authorization{}
	badNonce := false
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			writeJSON(w, map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			writeJSON(w, map[string]any{"keys": []any{map[string]string{"kty": "RSA", "kid": "test", "alg": "RS256", "use": "sig", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB"}}})
		case "/authorize":
			q := r.URL.Query()
			if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("client_id") != "console" {
				http.Error(w, "missing PKCE/nonce/client", 400)
				return
			}
			code := rand.Text()
			mu.Lock()
			codes[code] = authorization{q.Get("nonce"), q.Get("code_challenge")}
			mu.Unlock()
			callback, _ := url.Parse(q.Get("redirect_uri"))
			values := callback.Query()
			values.Set("state", q.Get("state"))
			values.Set("code", code)
			callback.RawQuery = values.Encode()
			http.Redirect(w, r, callback.String(), 303)
		case "/token":
			_ = r.ParseForm()
			mu.Lock()
			auth, ok := codes[r.Form.Get("code")]
			delete(codes, r.Form.Get("code"))
			wrongNonce := badNonce
			mu.Unlock()
			if !ok || oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")) != auth.challenge {
				http.Error(w, "invalid verifier", 400)
				return
			}
			if wrongNonce {
				auth.nonce = "wrong nonce"
			}
			payload := encode(map[string]string{"alg": "RS256", "kid": "test"}) + "." + encode(map[string]any{"iss": issuer, "aud": "console", "sub": "stable-user", "nonce": auth.nonce, "exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(), "preferred_username": "admin", "email": "admin@example.com"})
			digest := sha256.Sum256([]byte(payload))
			signature, e := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			if e != nil {
				http.Error(w, "sign", 500)
				return
			}
			writeJSON(w, map[string]any{"access_token": "test-access", "token_type": "Bearer", "expires_in": 60, "id_token": payload + "." + base64.RawURLEncoding.EncodeToString(signature)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	issuer = provider.URL
	c, _, err := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	c.PublicURL = "http://127.0.0.1"
	c.OIDC = []OIDCConfig{{ID: "test", Issuer: issuer, ClientID: "console", ClientSecret: "secret"}}
	if err = validateOIDC(c); err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	panel := httptest.NewServer(a)
	defer panel.Close()
	a.Config.PublicURL = panel.URL
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(raw string) *http.Response {
		t.Helper()
		r, e := client.Get(raw)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	start := func() string {
		t.Helper()
		r, e := client.Post(panel.URL+"/api/auth/oidc/test/start", "application/json", strings.NewReader("{}"))
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		var v map[string]string
		_ = json.NewDecoder(r.Body).Decode(&v)
		if r.StatusCode != 200 {
			t.Fatalf("start %d: %v", r.StatusCode, v)
		}
		res := get(v["url"])
		defer res.Body.Close()
		if res.StatusCode != 303 {
			t.Fatal("authorization redirect failed")
		}
		return res.Header.Get("Location")
	}
	callback := start()
	result := get(callback)
	result.Body.Close()
	if result.StatusCode != 303 || result.Header.Get("Location") != "/" {
		t.Fatal("callback failed", result.Header.Get("Location"))
	}
	res := get(panel.URL + "/api/me")
	var principal Principal
	_ = json.NewDecoder(res.Body).Decode(&principal)
	res.Body.Close()
	if res.StatusCode != 200 || principal.User.ID == "owner" || len(principal.Grants) != 0 {
		t.Fatal("external identity wrongly linked or granted access")
	}
	originalID := principal.User.ID
	// A consumed callback cannot be replayed, even with the original browser jar.
	replay := get(callback)
	replay.Body.Close()
	if !strings.Contains(replay.Header.Get("Location"), "login_error") {
		t.Fatal("callback replay accepted")
	}
	second := get(start())
	second.Body.Close()
	res = get(panel.URL + "/api/me")
	_ = json.NewDecoder(res.Body).Decode(&principal)
	res.Body.Close()
	if principal.User.ID != originalID {
		t.Fatal("stable subject created a second account")
	}
	// A signed token with a different nonce must not create a new session.
	before := 0
	_ = a.Store.DB.QueryRow("SELECT count(*) FROM sessions").Scan(&before)
	mu.Lock()
	badNonce = true
	mu.Unlock()
	wrong := get(start())
	wrong.Body.Close()
	if !strings.Contains(wrong.Header.Get("Location"), "login_error") {
		t.Fatal("wrong nonce accepted")
	}
	after := 0
	_ = a.Store.DB.QueryRow("SELECT count(*) FROM sessions").Scan(&after)
	if after != before {
		t.Fatal("wrong nonce created session")
	}
	// The callback must be bound to the initiating browser, not state alone.
	callback = start()
	stranger := &http.Client{CheckRedirect: client.CheckRedirect}
	res, err = stranger.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if !strings.Contains(res.Header.Get("Location"), "login_error") {
		t.Fatal("unbound browser accepted")
	}
}
