package panel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"ts-aio/internal/music"
	"ts-aio/internal/musicnet"
)

type App struct {
	sourceAccounts  sourceAccounts
	radioMu         sync.Mutex
	radioChoices    map[radioChoiceKey]radioChoice
	musicNetworkMu  sync.Mutex
	fileSlots       chan uint16
	musicSlots      chan struct{}
	Catalog         func() *music.Catalog
	Media           *music.Media
	Bots            *music.Bots
	DomesticNetwork *musicnet.Tunnel
	oidcProviders   sync.Map
	Config          Config
	Store           *Store
	Mux             *http.ServeMux
	Query           *QueryPool
	dummyHash       string
	loginSlots      chan struct{}
	limitMu         sync.Mutex
	attempts        map[string]attempt
}
type attempt struct {
	start time.Time
	count int
}
type Principal struct {
	User   User    `json:"user"`
	Grants []Grant `json:"grants"`
	CSRF   string  `json:"csrf"`
}
type apiError struct {
	code    int
	message string
}

func (e *apiError) Error() string         { return e.message }
func fail(code int, message string) error { return &apiError{code, message} }
func bad(message string) error            { return fail(400, message) }

func NewApp(c Config, assets fs.FS) (*App, error) {
	if err := validateOIDC(c); err != nil {
		return nil, err
	}
	store, err := OpenStore(c)
	if err != nil {
		return nil, err
	}
	dummy, err := hashPassword(rand.Text() + rand.Text())
	if err != nil {
		store.DB.Close()
		return nil, err
	}
	a := &App{Config: c, Store: store, Mux: http.NewServeMux(), Query: &QueryPool{}, Bots: &music.Bots{}, dummyHash: dummy, loginSlots: make(chan struct{}, 2), attempts: map[string]attempt{}}
	initialized := false
	defer func() {
		if !initialized && a.DomesticNetwork != nil {
			a.DomesticNetwork.Close()
		}
	}()
	var savedProxy string
	proxyErr := store.DB.QueryRow("SELECT proxy FROM music_network WHERE id=1").Scan(&savedProxy)
	if proxyErr == nil {
		c.MusicTools.Proxy, err = store.Decrypt(savedProxy)
		if err != nil {
			store.DB.Close()
			return nil, err
		}
	} else if !errors.Is(proxyErr, sql.ErrNoRows) {
		store.DB.Close()
		return nil, proxyErr
	}
	a.musicSlots = make(chan struct{}, 2)
	if err = a.restoreDomesticNetwork(context.Background()); err != nil {
		store.DB.Close()
		return nil, err
	}
	a.Catalog = sync.OnceValue(func() *music.Catalog {
		catalog := music.NewCatalog()
		catalog.YTDLP = c.MusicTools.YTDLP
		catalog.JSRuntime = c.MusicTools.JSRuntime
		catalog.Proxy = c.MusicTools.Proxy
		catalog.ExtractDirectory = filepath.Join(c.DataDir, "music-cache")
		catalog.DomesticProxy = a.DomesticNetwork.ProxyURL
		return catalog
	})
	if err = a.restoreSourcePolicy(context.Background()); err != nil {
		store.DB.Close()
		return nil, err
	}
	if err = a.restoreSourceAccounts(context.Background()); err != nil {
		store.DB.Close()
		return nil, err
	}
	a.Media, err = music.NewMedia(filepath.Join(c.DataDir, "music-cache"), "", a.Catalog)
	if err != nil {
		store.DB.Close()
		return nil, err
	}
	a.Bots.Media = a.Media
	a.Mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]string{"status": "ok"}) })
	a.Mux.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) { a.respond(w, r, a.login(w, r)) })
	a.route("GET /api/me", "", func(w http.ResponseWriter, r *http.Request, p Principal) error { writeJSON(w, p); return nil })
	a.route("POST /api/logout", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		cookie, _ := r.Cookie("tsaio_session")
		_, err := a.Store.DB.ExecContext(r.Context(), "DELETE FROM sessions WHERE token_hash=?", tokenHash(cookie.Value))
		if err != nil {
			return err
		}
		a.cookie(w, "", -1)
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	a.registerManagement()
	a.registerFiles()
	a.registerMusic()
	a.registerSourceAccounts()
	a.registerSourcePolicy()
	a.registerPreferences()
	a.registerDomesticNetwork()
	a.registerBots()
	a.registerPlayback()
	a.registerMusicChat()
	a.Bots.Chat = a.musicChat
	a.Bots.Startup = a.startupPlayback
	a.registerOIDC()
	a.registerTSLogin()
	if assets != nil {
		files := http.FileServer(http.FS(assets))
		a.Mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, r)
		}))
	}
	a.startSavedBots()
	initialized = true
	return a, nil
}
func (a *App) Close() error {
	a.Bots.Close()
	a.Media.Close()
	a.Catalog().Close()
	a.DomesticNetwork.Close()
	a.Query.Close()
	return a.Store.DB.Close()
}
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' https: data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Cache-Control", "no-store")
	}
	a.Mux.ServeHTTP(w, r)
}
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
func (a *App) respond(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	code, message := 500, "操作失败，请查看服务日志"
	var ae *apiError
	if errors.As(err, &ae) {
		code, message = ae.code, ae.message
	} else if errors.Is(err, sql.ErrNoRows) {
		code, message = 404, "未找到该记录"
	} else if errors.Is(err, context.Canceled) {
		code, message = 408, "请求已取消"
	} else {
		slog.Error("API request failed", "path", r.URL.Path, "error", err)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return fail(415, "请使用 application/json")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return bad("请求内容格式不正确")
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return bad("请求只能包含一个 JSON 对象")
	}
	return nil
}
func (a *App) sameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	expected := a.Config.PublicURL
	if expected == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		expected = scheme + "://" + r.Host
	}
	return origin == expected
}
func (a *App) cookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "tsaio_session", Value: value, Path: "/", HttpOnly: true, Secure: a.Config.TLSCert != "" || strings.HasPrefix(a.Config.PublicURL, "https://"), SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}
func (a *App) principal(r *http.Request) (Principal, error) {
	var p Principal
	cookie, e := r.Cookie("tsaio_session")
	if e != nil {
		return p, fail(401, "请先登录")
	}
	e = a.Store.DB.QueryRowContext(r.Context(), `SELECT u.id,u.username,u.disabled,s.csrf FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=? AND s.expires>? AND u.disabled=0`, tokenHash(cookie.Value), time.Now().Unix()).Scan(&p.User.ID, &p.User.Username, &p.User.Disabled, &p.CSRF)
	if errors.Is(e, sql.ErrNoRows) {
		return p, fail(401, "登录已失效，请重新登录")
	}
	if e != nil {
		return p, e
	}
	p.Grants, e = a.Store.Grants(r.Context(), p.User.ID)
	return p, e
}
func (a *App) route(pattern, capability string, fn func(http.ResponseWriter, *http.Request, Principal) error) {
	a.Mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		p, err := a.principal(r)
		if err == nil && r.Method != "GET" && (r.Header.Get("X-CSRF-Token") != p.CSRF || !a.sameOrigin(r)) {
			err = fail(403, "请求校验失败，请刷新页面后重试")
		}
		if err == nil && capability != "" && !allowed(p.Grants, capability, "", 0) {
			err = fail(403, "没有此操作的权限")
		}
		if err == nil {
			err = fn(w, r, p)
		}
		if r.Method != "GET" && p.User.ID != "" {
			outcome := "ok"
			if err != nil {
				outcome = "error"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if e := a.Store.Audit(ctx, p.User.ID, r.Method+" "+pattern, r.PathValue("id"), outcome); e != nil {
				slog.Error("audit write failed", "error", e)
			}
			cancel()
		}
		a.respond(w, r, err)
	})
}
func (a *App) limitLogin(r *http.Request) error {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	a.limitMu.Lock()
	now := time.Now()
	v := a.attempts[host]
	if now.Sub(v.start) > time.Minute {
		v = attempt{start: now}
	}
	if len(a.attempts) >= 4096 {
		for ip, entry := range a.attempts {
			if now.Sub(entry.start) > time.Minute {
				delete(a.attempts, ip)
			}
		}
	}
	if v.count >= 8 || len(a.attempts) >= 4096 {
		a.limitMu.Unlock()
		return fail(429, "登录尝试过多，请稍后再试")
	}
	v.count++
	a.attempts[host] = v
	a.limitMu.Unlock()
	return nil
}
func (a *App) login(w http.ResponseWriter, r *http.Request) error {
	if !a.sameOrigin(r) {
		return fail(403, "登录来源不匹配")
	}
	if err := a.limitLogin(r); err != nil {
		return err
	}
	select {
	case a.loginSlots <- struct{}{}:
		defer func() { <-a.loginSlots }()
	default:
		return fail(429, "登录处理中，请稍后再试")
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(w, r, &input); err != nil {
		return err
	}
	var u User
	var hash string
	err := a.Store.DB.QueryRowContext(r.Context(), "SELECT id,username,disabled,password_hash FROM users WHERE username=?", input.Username).Scan(&u.ID, &u.Username, &u.Disabled, &hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if hash == "" {
		hash = a.dummyHash
	}
	valid := checkPassword(hash, input.Password)
	if !valid || err != nil || u.Disabled {
		return fail(401, "账号或密码不正确")
	}
	p, err := a.newSession(w, r, u)
	if err == nil {
		writeJSON(w, p)
	}
	return err
}
func (a *App) newSession(w http.ResponseWriter, r *http.Request, u User) (Principal, error) {
	token, csrf := rand.Text()+rand.Text(), rand.Text()
	tx, err := a.Store.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return Principal{}, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM sessions WHERE expires<?", time.Now().Unix()); err != nil {
		return Principal{}, err
	}
	if _, err = tx.Exec("INSERT INTO sessions VALUES(?,?,?,?)", tokenHash(token), u.ID, csrf, time.Now().Add(12*time.Hour).Unix()); err != nil {
		return Principal{}, err
	}
	if err = tx.Commit(); err != nil {
		return Principal{}, err
	}
	grants, err := a.Store.Grants(r.Context(), u.ID)
	if err != nil {
		return Principal{}, err
	}
	a.cookie(w, token, 12*3600)
	return Principal{u, grants, csrf}, nil
}
func positiveID(raw string) (int64, error) {
	n, e := strconv.ParseInt(raw, 10, 64)
	if e != nil || n <= 0 {
		return 0, bad("ID 必须是正整数")
	}
	return n, nil
}
func validAddress(address string) bool {
	host, port, e := net.SplitHostPort(address)
	n, pe := strconv.Atoi(port)
	return e == nil && pe == nil && host != "" && n > 0 && n < 65536
}
func validateServer(v Server) error {
	if strings.TrimSpace(v.Name) == "" || len(v.Name) > 160 {
		return bad("连接名称不能为空或超过 160 字节")
	}
	if !validAddress(v.QueryAddress) || !validAddress(v.VoiceAddress) {
		return bad("地址必须使用 主机:端口 格式")
	}
	if v.ServerID < 1 {
		return bad("虚拟服务器 ID 必须大于 0")
	}
	if strings.ContainsAny(v.Username, "\r\n") || strings.ContainsAny(v.Password, "\r\n") {
		return bad("Query 凭据不能含换行符")
	}
	return nil
}
