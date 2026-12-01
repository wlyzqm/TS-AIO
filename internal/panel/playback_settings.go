package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"
	"ts-aio/internal/music"
)

func (a *App) playbackSettings(ctx context.Context, id string) (music.PlaybackSettings, error) {
	s := music.DefaultPlaybackSettings()
	var raw string
	err := a.Store.DB.QueryRowContext(ctx, "SELECT settings FROM bot_playback_settings WHERE bot_id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal([]byte(raw), &s)
	return s, err
}

func (a *App) registerPlaybackSettings() {
	a.route("GET /api/bots/{id}/playback-settings", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, err := a.playbackAccess(r, p, "music.manage")
		if err != nil {
			return err
		}
		writeJSON(w, struct {
			music.PlaybackSettings
			AutoStart bool `json:"auto_start"`
		}{b.PlaybackSettings, b.AutoStart})
		return nil
	})
	a.route("PUT /api/bots/{id}/playback-settings", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, err := a.playbackAccess(r, p, "music.manage")
		if err != nil {
			return err
		}
		input := struct {
			music.PlaybackSettings
			AutoStart *bool `json:"auto_start"`
		}{PlaybackSettings: music.DefaultPlaybackSettings()}
		if err = decode(w, r, &input); err != nil {
			return err
		}
		s := input.PlaybackSettings
		if err = s.Validate(); err != nil {
			return bad(err.Error())
		}
		s.StartupPlaylistName = ""
		if s.StartupPlaylistID != "" {
			var owner string
			var total int
			err = a.Store.DB.QueryRowContext(r.Context(), `SELECT user_id,name,(SELECT count(*) FROM music_playlist_tracks WHERE playlist_id=music_playlists.id) FROM music_playlists WHERE id=?`, s.StartupPlaylistID).Scan(&owner, &s.StartupPlaylistName, &total)
			if err != nil || (owner != p.User.ID && s.StartupPlaylistID != b.PlaybackSettings.StartupPlaylistID) {
				return fail(404, "启动歌单不存在或不可访问")
			}
			if total == 0 || total > 2000 {
				return bad("启动歌单须包含 1–2000 项内容")
			}
		}
		raw, _ := json.Marshal(s)
		tx, err := a.Store.DB.BeginTx(r.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if input.AutoStart != nil {
			if _, err = tx.ExecContext(r.Context(), "UPDATE bots SET auto_start=? WHERE id=?", *input.AutoStart, b.ID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(r.Context(), "INSERT INTO bot_playback_settings VALUES(?,?) ON CONFLICT(bot_id) DO UPDATE SET settings=excluded.settings", b.ID, string(raw))
		if err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		a.Bots.UpdatePlaybackSettings(b.ID, s)
		writeJSON(w, s)
		return nil
	})
}

func (a *App) startupPlayback(ctx context.Context, b music.BotConfig) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT track FROM music_playlist_tracks WHERE playlist_id=? ORDER BY position LIMIT 2001`, b.PlaybackSettings.StartupPlaylistID)
	if err != nil {
		return err
	}
	tracks := []music.Track{}
	for rows.Next() {
		var raw string
		var track music.Track
		if err = rows.Scan(&raw); err != nil {
			break
		}
		if err = json.Unmarshal([]byte(raw), &track); err != nil {
			break
		}
		tracks = append(tracks, track)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	if len(tracks) == 0 || len(tracks) > 2000 {
		return errors.New("歌单已删除、为空或超过 2000 项，请重新设置")
	}
	mode := b.PlaybackSettings.StartupMode
	if mode == "" {
		mode = "repeat_all"
	}
	if err = a.Bots.Control(b.ID, b.ChannelID, music.PlaybackCommand{Action: "mode", Mode: mode}); err != nil {
		return err
	}
	return a.enqueueMusic(ctx, b, tracks, "启动歌单", "bot:"+b.ID)
}
