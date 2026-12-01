package music

import (
	"context"
	"testing"
	"ts-aio/internal/audio"
)

func TestRequestPriorityAndManualOverride(t *testing.T) {
	providers := []string{"radio", "bilibili", "kuwo"}
	for _, current := range providers {
		for _, incoming := range providers {
			t.Run(current+"/"+incoming, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				ctrl, _ := audio.NewControl(50)
				before := Track{Reference: Reference{Provider: current}}
				after := Track{Reference: Reference{Provider: incoming}}
				r := &botRun{status: BotStatus{State: "connected", ChannelID: 1}, control: ctrl, trackCancel: cancel, playback: Playback{State: "preparing", Mode: "repeat_one", Paused: true, Current: &QueueTrack{Track: before}}}
				b := &Bots{runs: map[string]*botRun{"bot": r}}
				if e := b.Enqueue("bot", 1, []Track{after}, "listener"); e != nil {
					t.Fatal(e)
				}
				want := trackPriority(after) > trackPriority(before)
				if (ctx.Err() != nil) != want || want && r.playback.Paused {
					t.Fatal("incorrect priority interruption", r.playback, ctx.Err())
				}
			})
		}
	}
	ctrl, _ := audio.NewControl(50)
	r := &botRun{status: BotStatus{State: "connected", ChannelID: 1}, control: ctrl, playback: Playback{Mode: "sequential"}}
	b := &Bots{runs: map[string]*botRun{"bot": r}}
	tracks := []Track{{Title: "radio", Reference: Reference{Provider: "radio"}}, {Title: "video", Reference: Reference{Provider: "bilibili"}}, {Title: "song1", Reference: Reference{Provider: "kuwo"}}, {Title: "song2", Reference: Reference{Provider: "bandcamp"}}}
	if e := b.Enqueue("bot", 1, tracks, "listener"); e != nil {
		t.Fatal(e)
	}
	for i, title := range []string{"song1", "song2", "video", "radio"} {
		if r.playback.Queue[i].Track.Title != title {
			t.Fatal("queue priority/order", r.playback.Queue)
		}
	}
	if e := b.Control("bot", 1, PlaybackCommand{Action: "move", TrackID: r.playback.Queue[3].ID, Position: 0}); e == nil {
		t.Fatal("cross-class reorder accepted")
	}
	r.playback.Mode = "shuffle"
	for range 20 {
		if i := r.nextIndexLocked(); i > 1 {
			t.Fatal("shuffle bypassed priority", i)
		}
	}
	cmd, e := ParseChat("！抢播 4")
	if e != nil {
		t.Fatal(e)
	}
	if e = b.Control("bot", 1, cmd.Control); e != nil {
		t.Fatal(e)
	}
	if r.playback.Queue[r.nextIndexLocked()].Track.Title != "radio" {
		t.Fatal("explicit control override ignored")
	}
}
