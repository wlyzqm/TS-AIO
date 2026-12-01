package music

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"testing"
	"time"
	"ts-aio/internal/audio"
)

func TestBotCrossfadeQueueAndPreview(t *testing.T) {
	m, counts, _, _ := preloadFixture(t)
	control, _ := audio.NewControl(50)
	r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 3, CrossfadeEnabled: true, CrossfadeSeconds: 1}}, status: BotStatus{State: "connected", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: "sequential"}}
	manager := &Bots{runs: map[string]*botRun{"bot": r}}
	if err := manager.Enqueue("bot", 1, []Track{preloadItem("1").Track, preloadItem("4").Track, preloadItem("5").Track}, "test"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	done := make(chan struct{})

	preview, release, err := manager.Monitor("bot", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	transportHash, previewHash := sha256.New(), sha256.New()
	previewDone := make(chan struct{})
	previewCount := 0
	go func() {
		defer close(previewDone)
		for packet := range preview {
			previewHash.Write(packet)
			previewCount++
		}
	}()
	var identities []string
	go func() {
		defer close(done)
		r.playLoop(ctx, m, func(packet []byte) error {
			transportHash.Write(packet)
			identities = append(identities, r.playback.Current.Track.Reference.ID)
			return nil
		})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		p := manager.Playback("bot", 0)
		if p.State == "idle" && p.LastStats.Packets > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	release()
	<-previewDone
	if previewCount != len(identities) || !bytes.Equal(transportHash.Sum(nil), previewHash.Sum(nil)) {
		t.Fatal("preview differs from successfully sent TS packets", previewCount, len(identities))
	}
	p := manager.Playback("bot", 0)
	if len(identities) != 201 || p.LastStats.Packets != 201 || p.Total != 0 || p.Incoming != nil || len(p.Skipped) != 0 {
		t.Fatal("three-track crossfade did not complete as one 4-second stream", len(identities), p)
	}
	for index, want := range map[int]string{0: "1", 124: "1", 125: "4", 149: "4", 150: "5", 200: "5"} {
		if identities[index] != want {
			t.Fatal("visible track changed before/after audible boundary", index, identities[index], want)
		}
	}
	for _, id := range []int{1, 4, 5} {
		if counts[id].Load() != 1 {
			t.Fatal("duplicate download", id, counts[id].Load())
		}
	}
	if files, _ := os.ReadDir(m.Directory); len(files) != 0 {
		t.Fatal("sequence cache leaked", files)
	}
	t.Log("3 s + 1 s + 1 s, two 0.5 s overlaps = 201 packets; queue/current boundaries and cache cleanup verified")
}

func TestReservedSuccessorPauseSkipStopRecovery(t *testing.T) {
	for _, action := range []string{"next", "stop", "recover"} {
		t.Run(action, func(t *testing.T) {
			m, counts, _, _ := preloadFixture(t)
			control, _ := audio.NewControl(50)
			r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 1, CrossfadeEnabled: true, CrossfadeSeconds: 1}}, status: BotStatus{State: "connected", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: "sequential"}}
			manager := &Bots{runs: map[string]*botRun{"bot": r}}
			if err := manager.Enqueue("bot", 1, []Track{preloadItem("1").Track, preloadItem("4").Track}, "test"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			done := make(chan struct{})
			go func() { defer close(done); r.playLoop(ctx, m, func([]byte) error { return nil }) }()
			defer func() { cancel(); <-done }()
			wait := func(predicate func(Playback) bool) Playback {
				t.Helper()
				deadline := time.Now().Add(6 * time.Second)
				for time.Now().Before(deadline) {
					p := manager.Playback("bot", 0)
					if predicate(p) {
						return p
					}
					time.Sleep(5 * time.Millisecond)
				}
				t.Fatal("playback condition timed out", manager.Playback("bot", 0))
				return Playback{}
			}
			wait(func(p Playback) bool {
				return p.Incoming != nil && p.Current != nil && p.Current.Track.Reference.ID == "1"
			})
			if err := manager.Control("bot", 1, PlaybackCommand{Action: "pause"}); err != nil {
				t.Fatal(err)
			}
			paused := manager.Playback("bot", 0)
			time.Sleep(200 * time.Millisecond)
			after := manager.Playback("bot", 0)
			if after.PositionMS != paused.PositionMS || after.Current.Track.Reference.ID != "1" || after.Incoming == nil {
				t.Fatal("decoding advanced paused playback", paused, after)
			}
			if action == "recover" {
				r.mu.Lock()
				r.recovering = true
				r.mu.Unlock()
				cancel()
				<-done
				p := manager.Playback("bot", 0)
				if len(p.Queue) != 2 || p.Queue[0].Track.Reference.ID != "1" || p.Queue[1].Track.Reference.ID != "4" {
					t.Fatal("recovery lost current/reserved song", p.Queue)
				}
			} else {
				if err := manager.Control("bot", 1, PlaybackCommand{Action: action}); err != nil {
					t.Fatal(err)
				}
				if action == "next" {
					if err := manager.Control("bot", 1, PlaybackCommand{Action: "resume"}); err != nil {
						t.Fatal(err)
					}
					wait(func(p Playback) bool {
						return p.Current != nil && p.Current.Track.Reference.ID == "4" && p.PositionMS >= 100
					})
					if counts[4].Load() != 1 {
						t.Fatal("manual skip discarded the ready successor", counts[4].Load())
					}
				} else {
					wait(func(p Playback) bool { return p.State == "idle" && p.Incoming == nil })
					if p := manager.Playback("bot", 0); p.Total != 0 {
						t.Fatal("stop resurrected reserved track", p)
					}
				}
				cancel()
				<-done
			}
			if files, _ := os.ReadDir(m.Directory); len(files) != 0 {
				t.Fatal("interrupted sequence leaked cache", files)
			}
		})
	}
}

func TestCrossfadeRepeatAndShuffle(t *testing.T) {
	for _, mode := range []string{"repeat_one", "repeat_all", "shuffle"} {
		t.Run(mode, func(t *testing.T) {
			m, _, _, _ := preloadFixture(t)
			control, _ := audio.NewControl(50)
			r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 3, CrossfadeEnabled: true, CrossfadeSeconds: 1}}, status: BotStatus{State: "connected", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: mode}}
			manager := &Bots{runs: map[string]*botRun{"bot": r}}
			tracks := []Track{preloadItem("4").Track}
			if mode != "repeat_one" {
				tracks = append(tracks, preloadItem("5").Track)
			}
			if mode == "shuffle" {
				tracks = append(tracks, preloadItem("1").Track)
			}
			if err := manager.Enqueue("bot", 1, tracks, "test"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var starts []string
			target := 4
			if mode == "shuffle" {
				target = 3
			}
			r.playLoop(ctx, m, func([]byte) error {
				if r.playback.PositionMS == 0 {
					starts = append(starts, r.playback.Current.Track.Reference.ID)
					if len(starts) == target {
						cancel()
					}
				}
				return nil
			})
			if len(starts) != target {
				t.Fatal("sequence did not progress", mode, starts)
			}
			if mode == "shuffle" {
				seen := map[string]bool{}
				for _, id := range starts {
					if seen[id] {
						t.Fatal("shuffle duplicated a track", starts)
					}
					seen[id] = true
				}
			} else {
				for i, id := range starts {
					want := "4"
					if mode == "repeat_all" && i%2 == 1 {
						want = "5"
					}
					if id != want {
						t.Fatal("repeat order corrupted", mode, starts)
					}
				}
			}
			if p := manager.Playback("bot", 0); p.Total > len(tracks) {
				t.Fatal("repeat queue grew", p)
			}
			if files, _ := os.ReadDir(m.Directory); len(files) != 0 {
				t.Fatal("repeat/shuffle cache leaked", files)
			}
		})
	}
}
