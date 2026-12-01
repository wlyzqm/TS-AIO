package panel

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ts-aio/internal/music"
)

type playlist struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	SourceURL   string `json:"source_url"`
	Revision    int64  `json:"revision"`
	Total       int    `json:"total"`
	Cover       string `json:"cover"`
}
type playlistTrack struct {
	ID       string      `json:"id"`
	Position int         `json:"position"`
	AddedAt  int64       `json:"added_at"`
	Track    music.Track `json:"track"`
}

func playlistName(name, description string) error {
	if strings.TrimSpace(name) == "" || len([]rune(name)) > 100 || len(description) > 2000 {
		return bad("歌单名称应为 1–100 字，简介最多 2000 字节")
	}
	return nil
}
func (a *App) registerPlaylists(route func(string, bool, func(http.ResponseWriter, *http.Request, Principal) error), catalog func() *music.Catalog) {
	route("GET /api/music/playlists", false, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := a.list(r.Context(), `SELECT p.id,p.name,p.description,p.source_url,p.revision,(SELECT count(*) FROM music_playlist_tracks WHERE playlist_id=p.id) AS total,COALESCE((SELECT json_extract(track,'$.cover') FROM music_playlist_tracks WHERE playlist_id=p.id ORDER BY position LIMIT 1),'') AS cover FROM music_playlists p WHERE user_id=? ORDER BY updated_at DESC,id`, p.User.ID)
		if e != nil {
			return e
		}
		writeJSON(w, rows)
		return nil
	})
	route("POST /api/music/playlists", true, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var in struct {
			Name        string        `json:"name"`
			Description string        `json:"description"`
			URL         string        `json:"url"`
			Tracks      []music.Track `json:"tracks"`
		}
		if e := decode(w, r, &in); e != nil {
			return e
		}
		tracks := in.Tracks
		if in.URL != "" && in.Tracks != nil {
			return bad("链接与歌曲列表不能同时提交")
		}
		if in.URL != "" {
			if len(in.URL) > 4096 {
				return bad("歌单链接过长")
			}
			ref, e := music.Identify(in.URL, "", "")
			if e != nil {
				return bad(e.Error())
			}
			if ref.Kind != "playlist" {
				return bad("请粘贴歌单链接；单曲可从搜索结果添加")
			}
			collection, e := catalog().Read(r.Context(), ref)
			if e != nil {
				return fail(502, "歌单读取失败，请稍后重试或更换音源")
			}
			if !collection.Complete || collection.Total != len(collection.Tracks) {
				return fail(502, "音源未返回完整歌单，尚未导入")
			}
			tracks = collection.Tracks
			if in.Name == "" {
				in.Name = collection.Title
			}
		}
		if e := playlistName(in.Name, in.Description); e != nil {
			return e
		}
		if len(tracks) > 10000 {
			return bad("单个歌单最多 10000 首歌曲")
		}
		for i := range tracks {
			if e := validateTrack(&tracks[i]); e != nil {
				return e
			}
		}
		tx, e := a.Store.DB.BeginTx(r.Context(), nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		id := rand.Text()
		result, e := tx.ExecContext(r.Context(), `INSERT INTO music_playlists(id,user_id,name,description,source_url,updated_at) SELECT ?,?,?,?,?,? WHERE (SELECT count(*) FROM music_playlists WHERE user_id=?)<100`, id, p.User.ID, strings.TrimSpace(in.Name), in.Description, in.URL, time.Now().Unix(), p.User.ID)
		if e != nil {
			return e
		}
		n, _ := result.RowsAffected()
		if n == 0 {
			return fail(409, "最多创建 100 个歌单，请先删除不再需要的歌单")
		}
		stmt, e := tx.PrepareContext(r.Context(), `INSERT INTO music_playlist_tracks(id,playlist_id,position,track,added_at) VALUES(?,?,?,?,?)`)
		if e != nil {
			return e
		}
		defer stmt.Close()
		addedAt := time.Now().UnixMilli()
		for i, t := range tracks {
			b, _ := json.Marshal(t)
			if _, e = stmt.ExecContext(r.Context(), rand.Text(), id, i, string(b), addedAt); e != nil {
				return e
			}
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		writeJSON(w, map[string]any{"id": id, "total": len(tracks)})
		return nil
	})
	route("GET /api/music/playlists/{id}", false, func(w http.ResponseWriter, r *http.Request, p Principal) error {
		offset := 0
		var e error
		if r.URL.Query().Has("offset") {
			offset, e = strconv.Atoi(r.URL.Query().Get("offset"))
			if e != nil || offset < 0 || offset > 10000 {
				return bad("页码无效")
			}
		}
		tx, e := a.Store.DB.BeginTx(r.Context(), nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		var item playlist
		e = tx.QueryRowContext(r.Context(), `SELECT id,name,description,source_url,revision,(SELECT count(*) FROM music_playlist_tracks WHERE playlist_id=music_playlists.id),COALESCE((SELECT json_extract(track,'$.cover') FROM music_playlist_tracks WHERE playlist_id=music_playlists.id ORDER BY position LIMIT 1),'') FROM music_playlists WHERE id=? AND user_id=?`, r.PathValue("id"), p.User.ID).Scan(&item.ID, &item.Name, &item.Description, &item.SourceURL, &item.Revision, &item.Total, &item.Cover)
		if errors.Is(e, sql.ErrNoRows) {
			return fail(404, "歌单不存在")
		}
		if e != nil {
			return e
		}
		rows, e := tx.QueryContext(r.Context(), `SELECT id,position,track,added_at FROM music_playlist_tracks WHERE playlist_id=? ORDER BY position LIMIT 100 OFFSET ?`, item.ID, offset)
		if e != nil {
			return e
		}
		tracks := []playlistTrack{}
		for rows.Next() {
			var t playlistTrack
			var raw string
			if e = rows.Scan(&t.ID, &t.Position, &raw, &t.AddedAt); e != nil {
				rows.Close()
				return e
			}
			if e = json.Unmarshal([]byte(raw), &t.Track); e != nil {
				rows.Close()
				return e
			}
			tracks = append(tracks, t)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		writeJSON(w, map[string]any{"playlist": item, "tracks": tracks, "offset": offset})
		return nil
	})
	// Each edit has a revision: another tab cannot silently overwrite newer edits.
	edit := func(pattern string, fn func(*sql.Tx, *http.Request, string, json.RawMessage) error) {
		route(pattern, false, func(w http.ResponseWriter, r *http.Request, p Principal) error {
			var in struct {
				Revision int64           `json:"revision"`
				Data     json.RawMessage `json:"data"`
			}
			if e := decode(w, r, &in); e != nil {
				return e
			}
			tx, e := a.Store.DB.BeginTx(r.Context(), nil)
			if e != nil {
				return e
			}
			defer tx.Rollback()
			id := r.PathValue("id")
			var revision int64
			e = tx.QueryRowContext(r.Context(), `SELECT revision FROM music_playlists WHERE id=? AND user_id=?`, id, p.User.ID).Scan(&revision)
			if errors.Is(e, sql.ErrNoRows) {
				return fail(404, "歌单不存在")
			}
			if e != nil {
				return e
			}
			if revision != in.Revision {
				return fail(409, "歌单已在其他页面修改，请刷新后重试")
			}
			if e = fn(tx, r, id, in.Data); e != nil {
				return e
			}
			if _, e = tx.ExecContext(r.Context(), `UPDATE music_playlists SET revision=revision+1,updated_at=? WHERE id=?`, time.Now().Unix(), id); e != nil {
				return e
			}
			if e = tx.Commit(); e != nil {
				return e
			}
			writeJSON(w, map[string]any{"ok": true, "revision": revision + 1})
			return nil
		})
	}
	edit("PATCH /api/music/playlists/{id}", func(tx *sql.Tx, r *http.Request, id string, data json.RawMessage) error {
		var in struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if json.Unmarshal(data, &in) != nil {
			return bad("歌单信息无效")
		}
		if e := playlistName(in.Name, in.Description); e != nil {
			return e
		}
		_, e := tx.ExecContext(r.Context(), `UPDATE music_playlists SET name=?,description=? WHERE id=?`, strings.TrimSpace(in.Name), in.Description, id)
		return e
	})
	edit("DELETE /api/music/playlists/{id}", func(tx *sql.Tx, r *http.Request, id string, _ json.RawMessage) error {
		_, e := tx.ExecContext(r.Context(), `DELETE FROM music_playlists WHERE id=?`, id)
		return e
	})
	edit("POST /api/music/playlists/{id}/tracks", func(tx *sql.Tx, r *http.Request, id string, data json.RawMessage) error {
		var tracks []music.Track
		if len(data) > 0 && data[0] == '[' {
			if json.Unmarshal(data, &tracks) != nil {
				return bad("歌曲信息无效")
			}
		} else {
			var track music.Track
			if json.Unmarshal(data, &track) != nil {
				return bad("歌曲信息无效")
			}
			tracks = []music.Track{track}
		}
		if len(tracks) == 0 || len(tracks) > 2000 {
			return bad("每次可添加 1–2000 项内容")
		}
		for i := range tracks {
			if err := validateTrack(&tracks[i]); err != nil {
				return err
			}
		}
		var count int
		if err := tx.QueryRowContext(r.Context(), `SELECT count(*) FROM music_playlist_tracks WHERE playlist_id=?`, id).Scan(&count); err != nil {
			return err
		}
		if count+len(tracks) > 10000 {
			return fail(409, "单个歌单最多 10000 首歌曲")
		}
		addedAt := time.Now().UnixMilli()
		for i, track := range tracks {
			raw, _ := json.Marshal(track)
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO music_playlist_tracks(id,playlist_id,position,track,added_at) VALUES(?,?,?,?,?)`, rand.Text(), id, count+i, string(raw), addedAt); err != nil {
				return err
			}
		}
		return nil
	})
	edit("PUT /api/music/playlists/{id}/order", func(tx *sql.Tx, r *http.Request, id string, data json.RawMessage) error {
		var in struct {
			Sort string `json:"sort"`
		}
		if json.Unmarshal(data, &in) != nil {
			return bad("排序方式无效")
		}
		order := map[string]string{
			"duration_asc":  "(COALESCE(json_extract(track,'$.duration_ms'),0)<=0),json_extract(track,'$.duration_ms'),rowid",
			"duration_desc": "(COALESCE(json_extract(track,'$.duration_ms'),0)<=0),json_extract(track,'$.duration_ms') DESC,rowid",
			"added_asc":     "added_at,rowid", "added_desc": "added_at DESC,rowid DESC",
		}[in.Sort]
		if order == "" {
			return bad("排序方式无效")
		}
		// Materialize before updating: order the complete playlist, including other pages.
		_, err := tx.ExecContext(r.Context(), `WITH ranked AS MATERIALIZED (SELECT id,row_number() OVER (ORDER BY `+order+`)-1 AS position FROM music_playlist_tracks WHERE playlist_id=?) UPDATE music_playlist_tracks SET position=(SELECT position FROM ranked WHERE ranked.id=music_playlist_tracks.id) WHERE playlist_id=?`, id, id)
		return err
	})
	edit("DELETE /api/music/playlists/{id}/tracks/{track}", func(tx *sql.Tx, r *http.Request, id string, _ json.RawMessage) error {
		var position int
		e := tx.QueryRowContext(r.Context(), `SELECT position FROM music_playlist_tracks WHERE playlist_id=? AND id=?`, id, r.PathValue("track")).Scan(&position)
		if errors.Is(e, sql.ErrNoRows) {
			return fail(404, "歌曲已不在此歌单中")
		}
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(r.Context(), `DELETE FROM music_playlist_tracks WHERE playlist_id=? AND id=?`, id, r.PathValue("track")); e != nil {
			return e
		}
		_, e = tx.ExecContext(r.Context(), `UPDATE music_playlist_tracks SET position=position-1 WHERE playlist_id=? AND position>?`, id, position)
		return e
	})
	edit("PUT /api/music/playlists/{id}/tracks/{track}/position", func(tx *sql.Tx, r *http.Request, id string, data json.RawMessage) error {
		var in struct {
			Position *int `json:"position"`
		}
		if json.Unmarshal(data, &in) != nil || in.Position == nil {
			return bad("请选择歌曲的新位置")
		}
		var old, total int
		e := tx.QueryRowContext(r.Context(), `SELECT position,(SELECT count(*) FROM music_playlist_tracks WHERE playlist_id=?) FROM music_playlist_tracks WHERE playlist_id=? AND id=?`, id, id, r.PathValue("track")).Scan(&old, &total)
		if errors.Is(e, sql.ErrNoRows) {
			return fail(404, "歌曲已不在此歌单中")
		}
		if e != nil {
			return e
		}
		target := *in.Position
		if target < 0 || target >= total {
			return bad("歌曲位置超出歌单范围")
		}
		if _, e = tx.ExecContext(r.Context(), `UPDATE music_playlist_tracks SET position=CASE WHEN position=? THEN ? WHEN ?>? AND position>? AND position<=? THEN position-1 WHEN ?<? AND position>=? AND position<? THEN position+1 ELSE position END WHERE playlist_id=?`, old, target, target, old, old, target, target, old, target, old, id); e != nil {
			return e
		}
		return nil
	})
}
