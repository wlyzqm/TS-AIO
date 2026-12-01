package music

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"ts-aio/internal/audio"
)

func TestIterationQueueMetadataAndProxy(t *testing.T) {
	c := NewCatalog()
	c.spotify.client.Transport = testRoundTripper(func(*http.Request) (*http.Response, error) {
		t.Error("queued Spotify metadata must not be fetched again")
		return nil, errors.New("offline")
	})
	ref := Reference{Provider: "spotify", Kind: "track", ID: "5oz8r0saXBbQcu7anlDEQx"}
	original := Track{Reference: ref, Title: "Test Song", Artists: []string{"Test Artist"}, DurationMS: 5000}
	c.domestic = map[string]*domesticProvider{"kuwo": {api: &matchingProvider{durationProvider: durationProvider{source: "https://example.com/full.wav"}, provider: "kuwo", id: "123"}, gate: make(chan struct{}, 1)}}
	found := false
	for sources, err := range c.audioBatches(context.Background(), ref, original) {
		if err != nil {
			t.Fatal(err)
		}
		found = len(sources) > 0
		break
	}
	if !found {
		t.Fatal("domestic fallback not reached")
	}
	for _, value := range []string{"direct", "http://127.0.0.1:1080", "socks5://user:pass@127.0.0.1:1080"} {
		if err := c.SetProxy(value); err != nil {
			t.Fatal(err)
		}
		if c.ProxySetting() != value {
			t.Fatal("proxy not applied")
		}
	}
	for _, value := range []string{"ftp://host:21", "http://host:1080/path", "http://:1080"} {
		if ValidateProxy(value) == nil {
			t.Fatal("invalid proxy", value)
		}
	}
	if name := songNickname("昵称", Playback{}); name != "昵称[待机]" {
		t.Fatal(name)
	}
	p := Playback{State: "playing", Current: &QueueTrack{Track: Track{Title: "烟花易冷", Artists: []string{"周杰伦"}}}}
	if name := songNickname("昵称", p); name != "昵称[烟花易冷-周杰伦]" {
		t.Fatal(name)
	}
	if desc, _ := songMetadata(p); desc != "正在播放：烟花易冷-周杰伦" {
		t.Fatal(desc)
	}
	p.Current.Track.Title = strings.Repeat("长歌名", 30)
	if len([]rune(songNickname(strings.Repeat("名", 30), p))) > 30 {
		t.Fatal("nickname overflow")
	}
	ctrl, _ := audio.NewControl(50)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &botRun{status: BotStatus{State: "connected", ChannelID: 1}, control: ctrl, wake: make(chan struct{}, 1), trackCancel: cancel, playback: Playback{Paused: true, Mode: "shuffle", Queue: []QueueTrack{{ID: "a"}, {ID: "b"}}}}
	run.metadataWake = make(chan struct{}, 1)
	bots := &Bots{runs: map[string]*botRun{"bot": run}}
	for _, action := range []string{"pause", "resume"} {
		if err := bots.Control("bot", 1, PlaybackCommand{Action: action}); err != nil {
			t.Fatal(err)
		}
	}
	if len(run.metadataWake) != 1 {
		t.Fatal("state changes must coalesce into one metadata event")
	}
	<-run.metadataWake
	if err := bots.Control("bot", 1, PlaybackCommand{Action: "volume", Volume: 50}); err != nil {
		t.Fatal(err)
	}
	if len(run.metadataWake) != 0 {
		t.Fatal("volume must not refresh metadata")
	}
	cmd, err := ParseChat("！抢播 2")
	if err != nil {
		t.Fatal(err)
	}
	if err = bots.Control("bot", 1, cmd.Control); err != nil || run.nextIndexLocked() != 1 || run.playback.Paused || ctx.Err() == nil {
		t.Fatal("play now failed", err)
	}
	if err = bots.Control("bot", 1, PlaybackCommand{Action: "play_now", TrackID: "missing"}); err == nil {
		t.Fatal("stale song accepted")
	}
	if len(ChatHelp) > 900 {
		t.Fatal("chat help exceeds reply limit")
	}
	if _, err = ParseChat("!抢播 0"); err == nil {
		t.Fatal("invalid index accepted")
	}
}
