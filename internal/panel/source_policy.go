package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"ts-aio/internal/music"
)

func (a *App) restoreSourcePolicy(ctx context.Context) error {
	var raw string
	err := a.Store.DB.QueryRowContext(ctx, "SELECT policy FROM music_source_policy WHERE id=1").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var policy music.SourcePolicy
	if err = json.Unmarshal([]byte(raw), &policy); err != nil {
		return err
	}
	return a.Catalog().SetSourcePolicy(policy)
}

func (a *App) registerSourcePolicy() {
	a.route("GET /api/music/source-policy", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		if !hasMusic(p.Grants) && !allowed(p.Grants, "connections.manage", "", 0) {
			return fail(403, "没有音乐设置查看权限")
		}
		writeJSON(w, a.Catalog().SourcePolicy())
		return nil
	})
	a.route("PUT /api/music/source-policy", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var policy music.SourcePolicy
		if err := decode(w, r, &policy); err != nil {
			return err
		}
		if err := policy.Validate(); err != nil {
			return bad(err.Error())
		}
		a.musicNetworkMu.Lock()
		defer a.musicNetworkMu.Unlock()
		raw, _ := json.Marshal(policy)
		if _, err := a.Store.DB.ExecContext(r.Context(), "INSERT INTO music_source_policy VALUES(1,?) ON CONFLICT(id) DO UPDATE SET policy=excluded.policy", string(raw)); err != nil {
			return err
		}
		if err := a.Catalog().SetSourcePolicy(policy); err != nil {
			return err
		}
		writeJSON(w, a.Catalog().SourcePolicy())
		return nil
	})
}
