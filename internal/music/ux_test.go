package music

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDisplaySettingsAndStartupOnce(t *testing.T) {
	p := Playback{State: "playing", Current: &QueueTrack{Track: Track{Title: "歌曲", Cover: "https://example.com/cover.jpg"}}}
	for mask := 0; mask < 8; mask++ {
		settings := PlaybackSettings{HideNicknameStatus: mask&1 != 0, HideDescription: mask&2 != 0, HideAvatar: mask&4 != 0}
		name, desc, cover := playbackMetadata("TS/AIO", p, settings)
		if (name == "TS/AIO") != settings.HideNicknameStatus || (desc == "") != settings.HideDescription || (cover == "") != settings.HideAvatar {
			t.Fatalf("independent display switches: %d, %q, %q, %q", mask, name, desc, cover)
		}
	}
	calls := 0
	r := &botRun{startupPending: true, config: BotConfig{PlaybackSettings: PlaybackSettings{StartupPlaylistID: "list"}}, startup: func(context.Context, BotConfig) error { calls++; return errors.New("歌单已删除") }}
	r.startupPlayback(t.Context())
	r.startupPlayback(t.Context())
	if calls != 1 || !strings.Contains(r.status.StartupError, "歌单已删除") {
		t.Fatal("startup must report failure and never duplicate on reconnect", calls, r.status)
	}
	r.startupPending = true
	r.config.PlaybackSettings.StartupPlaylistID = ""
	r.startupPlayback(t.Context())
	if calls != 1 {
		t.Fatal("disabled startup ran")
	}
	if cmd, err := ParseChat("!电台 选 10"); err != nil || cmd.RadioChoice != 10 {
		t.Fatal(cmd, err)
	}
	if _, err := ParseChat("!电台 选 11"); err == nil {
		t.Fatal("out-of-range radio selection")
	}
}
