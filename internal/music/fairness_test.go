package music

import (
	"context"
	"fmt"
	"testing"
	"time"
	"ts-aio/internal/audio"
)

func TestFairRequestsAndRadioWait(t *testing.T) {
	ctrl, _ := audio.NewControl(50)
	r := &botRun{status: BotStatus{State: "connected", ChannelID: 1}, control: ctrl, playback: Playback{Mode: "sequential"}}
	b := &Bots{runs: map[string]*botRun{"bot": r}}
	video := func(id string) Track { return Track{Reference: Reference{Provider: "bilibili", ID: id}} }
	tracks := make([]Track, 1000)
	for i := range tracks {
		tracks[i] = video(fmt.Sprint(i))
	}
	if err := b.Enqueue("bot", 1, tracks, "same nickname", "user:a"); err != nil {
		t.Fatal(err)
	}
	current := r.playback.Queue[0]
	r.playback.Queue = r.playback.Queue[1:]
	r.playback.Current = &current
	r.servedLocked(current)
	if err := b.Enqueue("bot", 1, []Track{video("single")}, "same nickname", "user:b"); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"sequential", "repeat_one", "repeat_all", "shuffle"} {
		r.playback.Mode = mode
		if got := r.playback.Queue[r.nextIndexLocked()]; requestOwner(got) != "user:b" {
			t.Fatalf("%s starved single request: %s", mode, requestOwner(got))
		}
	}
	if !r.otherWaitingLocked(current) {
		t.Fatal("loop must yield")
	}
	// A second submission by A does not buy a second turn ahead of B.
	if err := b.Enqueue("bot", 1, []Track{video("extra")}, "renamed", "user:a"); err != nil {
		t.Fatal(err)
	}
	if requestOwner(r.playback.Queue[r.nextIndexLocked()]) != "user:b" {
		t.Fatal("submission bypassed fairness")
	}
	if n, err := b.CancelRequests("bot", 1, "user:a"); err != nil || n != 1000 {
		t.Fatal(n, err)
	}
	if len(r.playback.Queue) != 1 || requestOwner(r.playback.Queue[0]) != "user:b" {
		t.Fatal("withdraw touched another user")
	}
	if err := b.Enqueue("bot", 1, make([]Track, 2001), "a", "user:a"); err == nil {
		t.Fatal("per-user ceiling ignored")
	}
	r.playback.Queue = nil
	r.playback.Current = &QueueTrack{Track: Track{Reference: Reference{Provider: "radio", ID: "cnr1"}}, RequesterID: "user:a"}
	if err := b.Enqueue("bot", 1, []Track{r.playback.Current.Track}, "b", "user:b"); err != nil {
		t.Fatal(err)
	}
	if len(r.playback.Queue) != 0 || !r.radioDeadline.IsZero() {
		t.Fatal("same station restarted/queued")
	}
	station := Track{Reference: Reference{Provider: "radio", ID: "sztraffic"}}
	if err := b.Enqueue("bot", 1, []Track{station}, "b", "user:b"); err != nil {
		t.Fatal(err)
	}
	remaining := time.Until(r.radioDeadline)
	if remaining < 9*time.Minute || remaining > 10*time.Minute {
		t.Fatal("missing bounded radio turn", remaining)
	}
	deadline := r.radioDeadline
	b.Playback("bot", 0)
	if !r.radioDeadline.Equal(deadline) {
		t.Fatal("poll extended radio lock")
	}
	if _, err := b.CancelRequests("bot", 1, "user:b"); err != nil {
		t.Fatal(err)
	}
	if !r.radioDeadline.IsZero() {
		t.Fatal("absent listener still limits radio")
	}
}

func TestFairQueueRounds(t *testing.T) {
	r := &botRun{}
	for _, owner := range []string{"a", "a", "a", "b", "b", "c"} {
		r.playback.Queue = append(r.playback.Queue, QueueTrack{RequesterID: owner})
	}
	r.servedLocked(QueueTrack{RequesterID: "a"})
	r.sortQueueLocked()
	for i, want := range []string{"b", "c", "a", "b", "a", "a"} {
		if requestOwner(r.playback.Queue[i]) != want {
			t.Fatal("incorrect round", i, r.playback.Queue)
		}
	}
	// Sorting a displayed queue again cannot change its promised rounds.
	r.sortQueueLocked()
	if requestOwner(r.playback.Queue[0]) != "b" {
		t.Fatal("unstable queue")
	}
}

func TestSingleRepeatYieldsToOtherListener(t *testing.T) {
	media, _, _, _ := preloadFixture(t)
	ctrl, _ := audio.NewControl(50)
	r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 2}}, status: BotStatus{State: "connected", ChannelID: 1}, control: ctrl, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: "repeat_one"}}
	manager := &Bots{runs: map[string]*botRun{"bot": r}}
	if err := manager.Enqueue("bot", 1, []Track{preloadItem("1").Track}, "A", "a"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	started, other := make(chan struct{}, 1), make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.playLoop(ctx, media, func([]byte) error {
			if requestOwner(*r.playback.Current) == "a" {
				select {
				case started <- struct{}{}:
				default:
				}
			} else {
				select {
				case other <- struct{}{}:
				default:
				}
			}
			return nil
		})
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first listener did not start")
	}
	if err := manager.Enqueue("bot", 1, []Track{preloadItem("4").Track}, "B", "b"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-other:
	case <-ctx.Done():
		t.Fatal("single repeat monopolized playback")
	}
}

func TestReturningListenerKeepsTurn(t *testing.T) {
	r := &botRun{}
	c := QueueTrack{RequesterID: "c"}
	a := QueueTrack{RequesterID: "a"}
	b := QueueTrack{RequesterID: "b"}
	r.servedLocked(c)
	r.servedLocked(a)
	r.servedLocked(b)
	r.playback.Current = &b
	r.playback.Queue = []QueueTrack{c}
	r.sortQueueLocked() // A has no pending items, but has already had a turn.
	r.playback.Queue = append(r.playback.Queue, a)
	r.sortQueueLocked()
	if requestOwner(r.playback.Queue[0]) != "c" {
		t.Fatal("returning listener reset their turn")
	}
}
