package panel

import (
	"context"
	"crypto/rand"
	"net/http"
	"slices"
	"sync"
	"time"
	"ts-aio/internal/music"
)

type sourceLoginFlow struct {
	owner, provider   string
	expires, nextPoll time.Time
	login             *music.SourceLogin
}

type sourceAccounts struct {
	// Serialize administrator login flows.
	mu    sync.Mutex
	flows map[string]*sourceLoginFlow
}

func (a *App) restoreSourceAccounts(ctx context.Context) error {
	rows, err := a.Store.DB.QueryContext(ctx, "SELECT provider,session FROM music_accounts")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var provider, sealed string
		if err = rows.Scan(&provider, &sealed); err != nil {
			return err
		}
		if !slices.Contains(music.LoginProviders, provider) {
			continue
		}
		raw, e := a.Store.Decrypt(sealed)
		if e != nil {
			return e
		}
		if e = a.Catalog().RestoreSourceSession(ctx, provider, raw); e != nil {
			return e
		}
	}
	return rows.Err()
}

func (a *App) saveSourceAccount(ctx context.Context, provider, raw string) error {
	_, err := a.Store.DB.ExecContext(ctx, "INSERT INTO music_accounts VALUES(?,?,?) ON CONFLICT(provider) DO UPDATE SET session=excluded.session,updated_at=excluded.updated_at", provider, a.Store.Encrypt(raw), time.Now().Unix())
	if err != nil {
		return err
	}
	// Finish activation even when the browser disconnects after confirmation.
	return a.Catalog().RestoreSourceSession(context.Background(), provider, raw)
}

func (a *App) registerSourceAccounts() {
	accounts := &a.sourceAccounts
	accounts.flows = map[string]*sourceLoginFlow{}
	a.route("GET /api/music/accounts", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, err := a.Store.DB.QueryContext(r.Context(), "SELECT provider,updated_at FROM music_accounts")
		if err != nil {
			return err
		}
		defer rows.Close()
		saved := map[string]int64{}
		for rows.Next() {
			var provider string
			var at int64
			if err = rows.Scan(&provider, &at); err != nil {
				return err
			}
			saved[provider] = at
		}
		if err = rows.Err(); err != nil {
			return err
		}
		result := []map[string]any{}
		for _, provider := range music.LoginProviders {
			result = append(result, map[string]any{"provider": provider, "connected": saved[provider] > 0, "updated_at": saved[provider]})
		}
		writeJSON(w, result)
		return nil
	})
	a.route("POST /api/music/accounts/{provider}/qr", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		provider := r.PathValue("provider")
		if !slices.Contains(music.LoginProviders, provider) {
			return bad("该音源暂不支持扫码登录")
		}
		accounts.mu.Lock()
		defer accounts.mu.Unlock()
		now := time.Now()
		for id, f := range accounts.flows {
			if now.After(f.expires) {
				delete(accounts.flows, id)
				continue
			}
			if f.owner == p.User.ID && f.provider == provider {
				if now.Before(f.nextPoll) {
					return fail(429, "请稍后再生成二维码")
				}
				delete(accounts.flows, id)
			}
		}
		if len(accounts.flows) >= 4 {
			return fail(429, "已有多个扫码任务，请稍后重试")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		login, image, err := a.Catalog().StartSourceLogin(ctx, provider)
		if err != nil {
			return fail(502, err.Error())
		}
		id := rand.Text()
		expires := time.Now().Add(180 * time.Second)
		accounts.flows[id] = &sourceLoginFlow{owner: p.User.ID, provider: provider, expires: expires, nextPoll: time.Now().Add(3 * time.Second), login: login}
		writeJSON(w, map[string]any{"id": id, "image": image, "status": "waiting", "expires_at": expires.Unix()})
		return nil
	})
	// Polling can persist credentials, so it is a CSRF-protected POST, never GET.
	a.route("POST /api/music/accounts/{provider}/qr/{id}", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		accounts.mu.Lock()
		defer accounts.mu.Unlock()
		id := r.PathValue("id")
		f := accounts.flows[id]
		if f == nil || f.owner != p.User.ID || f.provider != r.PathValue("provider") {
			return fail(404, "扫码任务不存在")
		}
		if time.Now().After(f.expires) {
			delete(accounts.flows, id)
			writeJSON(w, map[string]string{"status": "expired"})
			return nil
		}
		if time.Now().Before(f.nextPoll) {
			return fail(429, "请等待三秒后查询")
		}
		f.nextPoll = time.Now().Add(3 * time.Second)
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		status, raw, err := f.login.Poll(ctx)
		if status == "failed" && err != nil {
			delete(accounts.flows, id)
			writeJSON(w, map[string]string{"status": status, "message": err.Error()})
			return nil
		}
		if err != nil {
			return fail(502, err.Error())
		}
		if status == "confirmed" {
			if err = a.saveSourceAccount(ctx, f.provider, raw); err != nil {
				return err
			}
		}
		if status == "confirmed" || status == "expired" || status == "failed" {
			delete(accounts.flows, id)
		}
		writeJSON(w, map[string]string{"status": status})
		return nil
	})
	a.route("DELETE /api/music/accounts/{provider}", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		provider := r.PathValue("provider")
		if !slices.Contains(music.LoginProviders, provider) {
			return bad("该音源暂不支持登录")
		}
		accounts.mu.Lock()
		defer accounts.mu.Unlock()
		if _, err := a.Store.DB.ExecContext(r.Context(), "DELETE FROM music_accounts WHERE provider=?", provider); err != nil {
			return err
		}
		if err := a.Catalog().RestoreSourceSession(context.Background(), provider, ""); err != nil {
			return err
		}
		for id, f := range accounts.flows {
			if f.provider == provider {
				delete(accounts.flows, id)
			}
		}
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	coverSlots := make(chan struct{}, 4)
	a.route("GET /api/music/cover", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		if !hasMusic(p.Grants) {
			return fail(403, "没有音乐浏览权限")
		}
		select {
		case coverSlots <- struct{}{}:
			defer func() { <-coverSlots }()
		case <-r.Context().Done():
			return r.Context().Err()
		}
		data, kind, err := a.Catalog().FetchBiliCover(r.Context(), r.URL.Query().Get("url"))
		if err != nil {
			return fail(502, err.Error())
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "private, max-age=86400")
		_, err = w.Write(data)
		return err
	})
}
