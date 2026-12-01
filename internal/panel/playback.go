package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"ts-aio/internal/audio"
	"ts-aio/internal/music"
)

func (a *App) playbackAccess(r *http.Request, p Principal, capability string) (music.BotConfig, error) {
	b, e := a.botConfig(r.Context(), r.PathValue("id"))
	if e != nil {
		return b, fail(404, "机器人不存在")
	}
	if !allowed(p.Grants, capability, b.ServerID, b.ChannelID) {
		return b, fail(403, "没有此频道的点歌台权限")
	}
	current := a.Bots.Status(b.ID).ChannelID
	if current > 0 && !allowed(p.Grants, capability, b.ServerID, current) {
		return b, fail(403, "机器人已进入其他频道，请重新选择点歌台")
	}
	return b, nil
}
func (a *App) registerPlayback() {
	a.registerPlaybackSettings()
	a.route("DELETE /api/bots/{id}/queue/mine", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, err := a.playbackAccess(r, p, "music.request")
		if err != nil {
			return err
		}
		n, err := a.Bots.CancelRequests(b.ID, b.ChannelID, "user:"+p.User.ID)
		if err != nil {
			return fail(409, err.Error())
		}
		writeJSON(w, map[string]any{"removed": n})
		return nil
	})
	a.route("GET /api/bots/{id}/preview", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		if !a.sameOrigin(r) {
			return fail(403, "请从控制台打开频道试听")
		}
		b, err := a.playbackAccess(r, p, "music.read")
		if err != nil {
			return err
		}
		packets, release, err := a.Bots.Monitor(b.ID, b.ChannelID)
		if err != nil {
			return fail(409, err.Error())
		}
		defer release()
		w.Header().Set("Content-Type", "audio/ogg; codecs=opus")
		w.Header().Set("X-Accel-Buffering", "no")
		control := http.NewResponseController(w)
		defer control.SetWriteDeadline(time.Time{})
		write := func(data []byte) error {
			if err := control.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
				return err
			}
			if _, err := w.Write(data); err != nil {
				return err
			}
			return control.Flush()
		}
		var stream audio.OpusPreview
		if err := write(stream.Headers()); err != nil {
			return nil
		}
		check := time.NewTicker(5 * time.Second)
		defer check.Stop()
		for {
			select {
			case <-r.Context().Done():
				return nil
			case <-check.C:
				// Long-lived streams must stop after logout or channel grant revocation.
				p, err = a.principal(r)
				if err != nil {
					return nil
				}
				if _, err = a.playbackAccess(r, p, "music.read"); err != nil {
					return nil
				}
			case packet, ok := <-packets:
				if !ok {
					return nil
				}
				page, err := stream.Packet(packet)
				if err != nil || write(page) != nil {
					return nil
				}
			}
		}
	})
	a.route("GET /api/bots/{id}/playback", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, e := a.playbackAccess(r, p, "music.read")
		if e != nil {
			return e
		}
		offset := 0
		if r.URL.Query().Has("offset") {
			offset, e = strconv.Atoi(r.URL.Query().Get("offset"))
			if e != nil || offset < 0 || offset > music.MaxQueueTracks {
				return bad("队列页码无效")
			}
		}
		writeJSON(w, map[string]any{"playback": a.Bots.Playback(b.ID, offset), "can_request": allowed(p.Grants, "music.request", b.ServerID, b.ChannelID), "can_control": allowed(p.Grants, "music.control", b.ServerID, b.ChannelID)})
		return nil
	})
	a.route("POST /api/bots/{id}/queue", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, e := a.playbackAccess(r, p, "music.request")
		if e != nil {
			return e
		}
		var in struct {
			Track      *music.Track  `json:"track"`
			Tracks     []music.Track `json:"tracks"`
			PlaylistID string        `json:"playlist_id"`
			ItemIDs    []string      `json:"item_ids"`
			URL        string        `json:"url"`
			Provider   string        `json:"provider"`
			Kind       string        `json:"kind"`
		}
		if e = decode(w, r, &in); e != nil {
			return e
		}
		kinds := 0
		if in.Tracks != nil {
			kinds++
		}
		if in.Track != nil {
			kinds++
		}
		if in.PlaylistID != "" {
			kinds++
		}
		if in.URL != "" {
			kinds++
		}
		if kinds != 1 {
			return bad("请选择歌曲、一个本地歌单或一个外部链接")
		}
		if in.ItemIDs != nil && (in.PlaylistID == "" || len(in.ItemIDs) == 0 || len(in.ItemIDs) > music.MaxQueueTracks) {
			return bad("请选择歌单中的歌曲")
		}
		wanted := make(map[string]bool, len(in.ItemIDs))
		for _, id := range in.ItemIDs {
			if wanted[id] {
				return bad("歌曲选择重复")
			}
			wanted[id] = true
		}
		tracks := in.Tracks
		if in.Tracks != nil {
			if len(tracks) == 0 || len(tracks) > 2000 {
				return bad("每次可添加 1–2000 项内容")
			}
			for i := range tracks {
				if e = validateTrack(&tracks[i]); e != nil {
					return e
				}
			}
		}
		if in.Track != nil {
			if e = validateTrack(in.Track); e != nil {
				return e
			}
			tracks = append(tracks, *in.Track)
		}
		if in.PlaylistID != "" {
			var owner string
			e = a.Store.DB.QueryRowContext(r.Context(), `SELECT user_id FROM music_playlists WHERE id=?`, in.PlaylistID).Scan(&owner)
			if e != nil || owner != p.User.ID {
				return fail(404, "歌单不存在")
			}
			rows, e := a.Store.DB.QueryContext(r.Context(), `SELECT t.id,t.track FROM music_playlist_tracks t JOIN music_playlists p ON p.id=t.playlist_id WHERE p.id=? AND p.user_id=? ORDER BY position LIMIT 10000`, in.PlaylistID, p.User.ID)
			if e != nil {
				return e
			}
			for rows.Next() {
				var id, data string
				var track music.Track
				if e = rows.Scan(&id, &data); e != nil {
					rows.Close()
					return e
				}
				if in.ItemIDs != nil && !wanted[id] {
					continue
				}
				if e = json.Unmarshal([]byte(data), &track); e != nil {
					rows.Close()
					return e
				}
				tracks = append(tracks, track)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return e
			}
		}
		if in.ItemIDs != nil && len(tracks) != len(wanted) {
			return fail(409, "部分歌曲已移除，请刷新歌单后重试")
		}
		if in.URL != "" {
			if len(in.URL) > 4096 {
				return bad("链接过长")
			}
			ref, e := music.Identify(in.URL, in.Provider, in.Kind)
			if e != nil {
				return bad(e.Error())
			}
			select {
			case a.musicSlots <- struct{}{}:
				defer func() { <-a.musicSlots }()
			default:
				return fail(429, "音源正在处理其他请求，请稍后重试")
			}
			ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
			defer cancel()
			collection, e := a.Catalog().Read(ctx, ref)
			if e != nil {
				return fail(502, "音源读取失败，请稍后重试")
			}
			tracks = collection.Tracks
		}
		// Refresh session grants after remote metadata work, then check channel codec.
		p, e = a.principal(r)
		if e != nil {
			return e
		}
		b, e = a.playbackAccess(r, p, "music.request")
		if e != nil {
			return e
		}
		if e = a.enqueueMusic(r.Context(), b, tracks, p.User.Username, "user:"+p.User.ID); e != nil {
			return e
		}
		writeJSON(w, map[string]any{"ok": true, "added": len(tracks)})
		return nil
	})
	a.route("POST /api/bots/{id}/playback", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, e := a.playbackAccess(r, p, "music.control")
		if e != nil {
			return e
		}
		var cmd music.PlaybackCommand
		if e = decode(w, r, &cmd); e != nil {
			return e
		}
		if e = a.Bots.Control(b.ID, b.ChannelID, cmd); e != nil {
			return fail(409, e.Error())
		}
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
}
