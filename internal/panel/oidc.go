package panel

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type oidcClient struct {
	OAuth    oauth2.Config
	Verifier *oidc.IDTokenVerifier
	Issuer   string
}

func secureAuthURL(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}
func validateOIDC(c Config) error {
	if len(c.OIDC) > 0 && !secureAuthURL(c.PublicURL) {
		return errors.New("启用 OIDC 时必须设置 HTTPS public_url；本机调试允许 HTTP 回环地址")
	}
	seen := map[string]bool{}
	for _, p := range c.OIDC {
		if p.ID == "" || len(p.ID) > 64 || seen[p.ID] {
			return errors.New("OIDC id 必须非空、唯一且不超过 64 字节")
		}
		for _, v := range p.ID {
			if !(v >= 'a' && v <= 'z' || v >= '0' && v <= '9' || v == '-' || v == '_') {
				return errors.New("OIDC id 仅允许小写英文字母、数字、横线或下划线")
			}
		}
		if p.ClientID == "" || !secureAuthURL(p.Issuer) {
			return fmt.Errorf("OIDC %s 缺少 client_id 或有效 HTTPS issuer", p.ID)
		}
		seen[p.ID] = true
	}
	return nil
}
func (a *App) oidcClient(ctx context.Context, id string) (*oidcClient, error) {
	var config *OIDCConfig
	for i := range a.Config.OIDC {
		if a.Config.OIDC[i].ID == id {
			config = &a.Config.OIDC[i]
			break
		}
	}
	if config == nil {
		return nil, fail(404, "未配置此登录方式")
	}
	if cached, ok := a.oidcProviders.Load(id); ok {
		return cached.(*oidcClient), nil
	}
	client := &http.Client{Timeout: 10 * time.Second}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), config.Issuer)
	if err != nil {
		return nil, fail(502, "无法连接身份服务，请稍后重试或使用账号密码登录")
	}
	var metadata struct {
		Keys string `json:"jwks_uri"`
	}
	if err = provider.Claims(&metadata); err != nil || !secureAuthURL(metadata.Keys) {
		return nil, fail(502, "身份服务返回了无效的签名密钥地址")
	}
	endpoint := provider.Endpoint()
	if !secureAuthURL(endpoint.AuthURL) || !secureAuthURL(endpoint.TokenURL) {
		return nil, fail(502, "身份服务返回了无效的授权地址")
	}
	value := &oidcClient{OAuth: oauth2.Config{ClientID: config.ClientID, ClientSecret: config.ClientSecret, Endpoint: endpoint, RedirectURL: a.Config.PublicURL + "/api/auth/oidc/" + id + "/callback", Scopes: []string{oidc.ScopeOpenID, oidc.ScopeProfile}}, Verifier: provider.Verifier(&oidc.Config{ClientID: config.ClientID}), Issuer: config.Issuer}
	actual, _ := a.oidcProviders.LoadOrStore(id, value)
	return actual.(*oidcClient), nil
}
func (a *App) registerOIDC() {
	a.Mux.HandleFunc("GET /api/auth/methods", func(w http.ResponseWriter, r *http.Request) {
		methods := []map[string]string{}
		for _, p := range a.Config.OIDC {
			label := p.Label
			if label == "" {
				label = p.ID
			}
			methods = append(methods, map[string]string{"id": p.ID, "label": label, "kind": "oidc"})
		}
		servers, err := a.list(r.Context(), "SELECT s.id,s.name FROM servers s JOIN ts_login_servers l ON l.server_id=s.id ORDER BY s.name")
		if err != nil {
			a.respond(w, r, err)
			return
		}
		writeJSON(w, map[string]any{"password": true, "providers": methods, "teamspeak_servers": servers})
	})
	a.Mux.HandleFunc("POST /api/auth/oidc/{provider}/start", func(w http.ResponseWriter, r *http.Request) { a.respond(w, r, a.startOIDC(w, r)) })
	a.Mux.HandleFunc("GET /api/auth/oidc/{provider}/callback", func(w http.ResponseWriter, r *http.Request) {
		if err := a.finishOIDC(w, r); err != nil {
			message := "身份登录未完成，请重新尝试"
			var e *apiError
			if errors.As(err, &e) {
				message = e.message
			}
			http.Redirect(w, r, "/?login_error="+url.QueryEscape(message), http.StatusSeeOther)
		}
	})
}
func (a *App) flowCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "tsaio_login_flow", Value: value, Path: "/api/auth/oidc/", HttpOnly: true, Secure: strings.HasPrefix(a.Config.PublicURL, "https://"), SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}
func (a *App) startOIDC(w http.ResponseWriter, r *http.Request) error {
	if !a.sameOrigin(r) {
		return fail(403, "登录来源不匹配")
	}
	if err := a.limitLogin(r); err != nil {
		return err
	}
	client, err := a.oidcClient(r.Context(), r.PathValue("provider"))
	if err != nil {
		return err
	}
	state, cookie, nonce := rand.Text()+rand.Text(), rand.Text()+rand.Text(), rand.Text()+rand.Text()
	verifier := oauth2.GenerateVerifier()
	tx, err := a.Store.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM auth_flows WHERE expires<?", time.Now().Unix()); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO auth_flows VALUES(?,?,?,?,?,?)", tokenHash(state), tokenHash(cookie), r.PathValue("provider"), a.Store.Encrypt(verifier), nonce, time.Now().Add(10*time.Minute).Unix()); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	a.flowCookie(w, cookie, 600)
	writeJSON(w, map[string]string{"url": client.OAuth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))})
	return nil
}
func (a *App) finishOIDC(w http.ResponseWriter, r *http.Request) error {
	cookie, err := r.Cookie("tsaio_login_flow")
	if err != nil {
		return fail(400, "登录流程已失效，请重新开始")
	}
	a.flowCookie(w, "", -1)
	var encrypted, nonce string
	err = a.Store.DB.QueryRowContext(r.Context(), "DELETE FROM auth_flows WHERE state_hash=? AND cookie_hash=? AND provider=? AND expires>? RETURNING verifier,nonce", tokenHash(r.URL.Query().Get("state")), tokenHash(cookie.Value), r.PathValue("provider"), time.Now().Unix()).Scan(&encrypted, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(400, "登录校验失败或已过期，请重新开始")
	}
	if err != nil {
		return err
	}
	if r.URL.Query().Get("error") != "" || r.URL.Query().Get("code") == "" {
		return fail(400, "身份服务未完成授权")
	}
	client, err := a.oidcClient(r.Context(), r.PathValue("provider"))
	if err != nil {
		return err
	}
	verifier, err := a.Store.Decrypt(encrypted)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	token, err := client.OAuth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		return fail(401, "身份服务授权码校验失败")
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return fail(401, "身份服务未返回身份令牌")
	}
	identity, err := client.Verifier.Verify(ctx, raw)
	if err != nil {
		return fail(401, "身份令牌校验失败")
	}
	if subtle.ConstantTimeCompare([]byte(identity.Nonce), []byte(nonce)) != 1 || identity.Subject == "" {
		return fail(401, "身份令牌与本次登录不匹配")
	}
	var claims struct {
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
	}
	if err = identity.Claims(&claims); err != nil {
		return fail(401, "无法读取身份资料")
	}
	display := claims.PreferredUsername
	if display == "" {
		display = claims.Name
	}
	if display == "" {
		display = "OIDC 用户"
	}
	u, err := a.externalUser(r.Context(), "oidc", client.Issuer, identity.Subject, display)
	if err != nil {
		return err
	}
	if _, err = a.newSession(w, r, u); err != nil {
		return err
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}

// External identities are keyed by verified issuer+subject, never by email/name.
// New identities have no grants until an administrator assigns a role.
func (a *App) externalUser(ctx context.Context, kind, issuer, subject, name string) (User, error) {
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var u User
	err = tx.QueryRow("SELECT u.id,u.username,u.disabled FROM identities i JOIN users u ON u.id=i.user_id WHERE i.kind=? AND i.issuer=? AND i.subject=?", kind, issuer, subject).Scan(&u.ID, &u.Username, &u.Disabled)
	if errors.Is(err, sql.ErrNoRows) {
		suffix := rand.Text()
		runes := []rune(strings.TrimSpace(name))
		if len(runes) > 40 {
			runes = runes[:40]
		}
		u = User{ID: rand.Text(), Username: string(runes) + " · " + suffix[:8]}
		if _, err = tx.Exec("INSERT INTO users(id,username,created_at) VALUES(?,?,?)", u.ID, u.Username, time.Now().Unix()); err != nil {
			return u, err
		}
		if _, err = tx.Exec("INSERT INTO identities VALUES(?,?,?,?)", kind, issuer, subject, u.ID); err != nil {
			return u, err
		}
	} else if err != nil {
		return u, err
	}
	if u.Disabled {
		return u, fail(403, "此面板账号已停用")
	}
	return u, tx.Commit()
}
