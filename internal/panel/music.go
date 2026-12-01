package panel

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ts-aio/internal/music"
)

// Catalog metadata and personal favorites do not access a TS channel. Playback
// requests must separately enforce their target server/channel grants.
func hasMusic(grants []Grant) bool {
	for _, g := range grants {
		for _, c := range g.Capabilities {
			if c == "*" || c == "music.read" {
				return true
			}
		}
	}
	return false
}
func (a *App) registerMusic() {
	a.route("GET /api/music/network", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		raw := a.Catalog().ProxySetting()
		masked := raw
		hasPassword := false
		if u, err := url.Parse(raw); err == nil && u.User != nil {
			_, hasPassword = u.User.Password()
			if hasPassword {
				u.User = url.User(u.User.Username())
				masked = u.String()
			}
		}
		writeJSON(w, map[string]any{"proxy": masked, "has_password": hasPassword})
		return nil
	})
	a.route("PUT /api/music/network", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		a.musicNetworkMu.Lock()
		defer a.musicNetworkMu.Unlock()
		var in struct {
			Proxy string `json:"proxy"`
		}
		if err := decode(w, r, &in); err != nil {
			return err
		}
		in.Proxy = strings.TrimSpace(in.Proxy)
		if len(in.Proxy) > 2048 {
			return bad("代理地址过长")
		}
		if err := music.ValidateProxy(in.Proxy); err != nil {
			return bad(err.Error())
		}
		if _, err := a.Store.DB.ExecContext(r.Context(), "INSERT INTO music_network VALUES(1,?) ON CONFLICT(id) DO UPDATE SET proxy=excluded.proxy", a.Store.Encrypt(in.Proxy)); err != nil {
			return err
		}
		if err := a.Catalog().SetProxy(in.Proxy); err != nil {
			return err
		}
		a.Media.Close()
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	catalog := a.Catalog
	slots := a.musicSlots
	route := func(pattern string, remote bool, fn func(http.ResponseWriter, *http.Request, Principal) error) {
		a.route(pattern, "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
			if !hasMusic(p.Grants) {
				return fail(403, "没有音乐浏览权限")
			}
			if remote {
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				default:
					return fail(429, "音源正在处理其他请求，请稍后重试")
				}
				ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
				defer cancel()
				r = r.WithContext(ctx)
			}
			return fn(w, r, p)
		})
	}
	sourceError := func(err error) error {
		if errors.Is(err, music.ErrExtractorUnavailable) {
			return fail(503, err.Error())
		}
		var sourceErr music.SourceError
		if errors.As(err, &sourceErr) {
			return fail(502, sourceErr.Error())
		}
		slog.Warn("music catalog request failed", "error", err)
		return fail(502, "音源暂时未返回结果，请稍后重试或切换平台")
	}
	route("GET /api/music/radios", true, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := catalog().Radios(r.Context(), r.URL.Query().Get("q"))
		if e != nil {
			return sourceError(e)
		}
		writeJSON(w, rows)
		return nil
	})

	route("GET /api/music/search", true, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		q := r.URL.Query()
		page := 1
		if q.Has("page") {
			var e error
			page, e = strconv.Atoi(q.Get("page"))
			if e != nil {
				return bad("页码无效")
			}
		}
		if page < 1 || page > 100 || strings.TrimSpace(q.Get("q")) == "" || len(q.Get("q")) > 500 {
			return bad("请输入有效搜索词和页码")
		}
		if q.Get("provider") != "auto" && !connectedSource(q.Get("provider")) {
			return bad("该平台尚未连接")
		}
		tracks, e := catalog().Search(r.Context(), q.Get("provider"), q.Get("q"), page)
		if e != nil {
			return sourceError(e)
		}
		writeJSON(w, tracks)
		return nil
	})
	route("GET /api/music/resolve", true, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		ref, e := music.Identify(r.URL.Query().Get("url"), r.URL.Query().Get("provider"), r.URL.Query().Get("kind"))
		if e != nil {
			return bad(e.Error())
		}
		if !connectedSource(ref.Provider) {
			return bad("链接已识别，当前该平台的音源适配器尚未连接")
		}
		collection, e := catalog().Read(r.Context(), ref)
		if e != nil {
			return sourceError(e)
		}
		writeJSON(w, collection)
		return nil
	})
	route("GET /api/music/library", false, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := a.Store.DB.QueryContext(r.Context(), "SELECT track FROM music_library WHERE user_id=? ORDER BY added_at DESC,rowid DESC LIMIT 500", p.User.ID)
		if e != nil {
			return e
		}
		defer rows.Close()
		tracks := []json.RawMessage{}
		for rows.Next() {
			var data string
			if e = rows.Scan(&data); e != nil {
				return e
			}
			tracks = append(tracks, json.RawMessage(data))
		}
		if e = rows.Err(); e != nil {
			return e
		}
		writeJSON(w, tracks)
		return nil
	})
	route("PUT /api/music/library", false, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var track music.Track
		if e := decode(w, r, &track); e != nil {
			return e
		}
		if e := validateTrack(&track); e != nil {
			return e
		}
		ref := track.Reference
		data, _ := json.Marshal(track)
		result, e := a.Store.DB.ExecContext(r.Context(), `INSERT INTO music_library(user_id,provider,track_id,track,added_at)
   SELECT ?,?,?,?,? WHERE (SELECT count(*) FROM music_library WHERE user_id=?)<500
   OR EXISTS(SELECT 1 FROM music_library WHERE user_id=? AND provider=? AND track_id=?)
   ON CONFLICT(user_id,provider,track_id) DO UPDATE SET track=excluded.track`, p.User.ID, ref.Provider, ref.ID, string(data), time.Now().Unix(), p.User.ID, p.User.ID, ref.Provider, ref.ID)
		if e != nil {
			return e
		}
		n, _ := result.RowsAffected()
		if n == 0 {
			return fail(409, "音乐库最多保存 500 首歌曲，请先移除一些收藏")
		}
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	route("DELETE /api/music/library/{provider}/{track}", false, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		_, e := a.Store.DB.ExecContext(r.Context(), "DELETE FROM music_library WHERE user_id=? AND provider=? AND track_id=?", p.User.ID, r.PathValue("provider"), r.PathValue("track"))
		if e != nil {
			return e
		}
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	a.registerPlaylists(route, catalog)
}
func validateTrack(track *music.Track) error {
	ref, e := music.Identify(track.Reference.ID, track.Reference.Provider, "track")
	if e != nil {
		return bad(e.Error())
	}
	track.Reference = ref
	if strings.TrimSpace(track.Title) == "" || len(track.Title) > 1000 || len(track.Album) > 1000 || len(track.Artists) > 30 || len(track.Cover) > 4096 || track.DurationMS < 0 || track.DurationMS > 86400000 {
		return bad("歌曲信息无效")
	}
	for _, artist := range track.Artists {
		if len(artist) > 1000 {
			return bad("歌手名称过长")
		}
	}
	if track.Cover != "" {
		u, e := url.Parse(track.Cover)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			track.Cover = ""
		}
	}

	return nil
}
func connectedSource(s string) bool {
	return s == "bilibili" || s == "bandcamp" || s == "radio" || s == "kuwo" || s == "qq" || s == "kugou" || s == "youtube" || s == "youtube_music" || s == "soundcloud" || s == "spotify"
}
