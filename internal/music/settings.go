package music

import "errors"

type PlaybackSettings struct {
	HideNicknameStatus  bool   `json:"hide_nickname_status"`
	HideDescription     bool   `json:"hide_description"`
	HideAvatar          bool   `json:"hide_avatar"`
	StartupPlaylistID   string `json:"startup_playlist_id"`
	StartupPlaylistName string `json:"startup_playlist_name"`
	StartupMode         string `json:"startup_mode"`
	PreloadCount        int    `json:"preload_count"`
	CrossfadeEnabled    bool   `json:"crossfade_enabled"`
	CrossfadeSeconds    int    `json:"crossfade_seconds"`
}

func DefaultPlaybackSettings() PlaybackSettings {
	return PlaybackSettings{PreloadCount: 3, CrossfadeSeconds: 5}
}

func (s PlaybackSettings) Validate() error {
	if s.PreloadCount < 0 || s.PreloadCount > 5 {
		return errors.New("预载数量须为 0–5 首，0 表示关闭")
	}
	if s.CrossfadeSeconds < 0 || s.CrossfadeSeconds > 12 {
		return errors.New("淡入淡出时长须为 0–12 秒")
	}
	if s.StartupMode != "" && s.StartupMode != "sequential" && s.StartupMode != "repeat_all" && s.StartupMode != "shuffle" {
		return errors.New("启动播放顺序无效")
	}
	return nil
}

func (m *Bots) UpdatePlaybackSettings(id string, settings PlaybackSettings) {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r != nil {
		r.mu.Lock()
		r.config.PlaybackSettings = settings
		r.wakePrefetchLocked()
		r.wakeMetadataLocked()
		r.mu.Unlock()
	}
}
