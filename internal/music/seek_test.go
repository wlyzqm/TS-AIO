package music

import (
	"context"
	"os"
	"testing"
	"time"
	"ts-aio/internal/audio"
)

func TestSeekKeepsPausedTrackQueueAndCache(t *testing.T) {
	m, counts, _, _ := preloadFixture(t)
	control, _ := audio.NewControl(50)
	r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 2, CrossfadeEnabled: true, CrossfadeSeconds: 1}}, status: BotStatus{State: "connected", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: "sequential"}}
	manager := &Bots{runs: map[string]*botRun{"seek": r}}
	if err := manager.Enqueue("seek", 1, []Track{preloadItem("1").Track, preloadItem("1").Track, preloadItem("4").Track}, "test"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); r.playLoop(ctx, m, func([]byte) error { return nil }) }()
	defer func() { cancel(); <-done }()
	wait := func(check func(Playback) bool) Playback {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			p := manager.Playback("seek", 0)
			if check(p) {
				return p
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("seek state timeout", manager.Playback("seek", 0))
		return Playback{}
	}
	p := wait(func(p Playback) bool { return p.PositionMS >= 100 && p.Current != nil && p.Incoming != nil })
	id := p.Current.ID
	// Metadata can be longer than the cached audio; seek uses measured duration.
	r.mu.Lock()
	r.playback.Current.Track.DurationMS = 9000
	r.mu.Unlock()
	if err := manager.Control("seek", 1, PlaybackCommand{Action: "seek", TrackID: "stale", PositionMS: 1000}); err == nil {
		t.Fatal("stale track seek accepted")
	}
	if err := manager.Control("seek", 1, PlaybackCommand{Action: "seek", TrackID: id, PositionMS: 3000}); err == nil {
		t.Fatal("out-of-range seek accepted")
	}
	if err := manager.Control("seek", 1, PlaybackCommand{Action: "pause"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Control("seek", 1, PlaybackCommand{Action: "seek", TrackID: id, PositionMS: 1200}); err != nil {
		t.Fatal(err)
	}
	p = wait(func(p Playback) bool { return p.PositionMS == 1200 && p.Paused })
	if p.Current.ID != id || p.Total != 2 || p.Incoming != nil {
		t.Fatal("seek consumed or changed queue", p)
	}
	if err := manager.Control("seek", 1, PlaybackCommand{Action: "seek", TrackID: id, PositionMS: 400}); err != nil {
		t.Fatal(err)
	}
	wait(func(p Playback) bool { return p.PositionMS == 400 && p.Paused })
	if err := manager.Control("seek", 1, PlaybackCommand{Action: "resume"}); err != nil {
		t.Fatal(err)
	}
	wait(func(p Playback) bool { return p.PositionMS >= 500 && p.Current != nil && p.Current.ID == id })
	if counts[1].Load() != 1 {
		t.Fatal("seek downloaded cached audio again", counts[1].Load())
	}
	if err := manager.Control("seek", 1, PlaybackCommand{Action: "stop"}); err != nil {
		t.Fatal(err)
	}
	wait(func(p Playback) bool { return p.State == "idle" })
	cancel()
	<-done
	if files, _ := os.ReadDir(m.Directory); len(files) != 0 {
		t.Fatal("seek left cached files", files)
	}
}
