package music

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
	"ts-aio/internal/audio"
)

// Opt-in: real FFmpeg, two logical channels and repeated listener churn. The
// transport sink is local; this does not claim a live TS or Windows soak.
func TestPlaybackResourceSoak(t *testing.T) {
	raw := os.Getenv("TSAIO_TEST_SOAK")
	if raw == "" {
		t.Skip("set TSAIO_TEST_SOAK=5m (or longer)")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration < 30*time.Second {
		t.Fatal("soak duration must be at least 30s")
	}
	m, _, _, _ := preloadFixture(t)
	manager := &Bots{runs: make(map[string]*botRun)}
	ctx, cancel := context.WithCancel(context.Background())
	var completed []chan struct{}
	defer func() {
		cancel()
		for _, done := range completed {
			<-done
		}
	}()
	var sent, heard atomic.Int64
	for channel := int64(1); channel <= 2; channel++ {
		control, _ := audio.NewControl(50)
		r := &botRun{config: BotConfig{PlaybackSettings: DefaultPlaybackSettings()}, status: BotStatus{State: "connected", ChannelID: channel}, control: control, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: "sequential"}}
		manager.runs[strconv.FormatInt(channel, 10)] = r
		done := make(chan struct{})
		completed = append(completed, done)
		go func() { defer close(done); r.playLoop(ctx, m, func([]byte) error { sent.Add(1); return nil }) }()
	}
	wait := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("soak operation did not settle")
	}
	type sample struct {
		heap            uint64
		goroutines, fds int
	}
	measure := func() sample {
		runtime.GC()
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		fds, _ := os.ReadDir("/proc/self/fd")
		return sample{mem.HeapAlloc, runtime.NumGoroutine(), len(fds)}
	}
	var baseline sample
	var peak sample
	start := time.Now()
	rounds := 0
	for time.Since(start) < duration {
		rounds++
		before := sent.Load()
		var releases []func()
		var readers []chan struct{}
		for channel := int64(1); channel <= 2; channel++ {
			id := strconv.FormatInt(channel, 10)
			packets, release, e := manager.Monitor(id, channel)
			if e != nil {
				t.Fatal(e)
			}
			releases = append(releases, release)
			reader := make(chan struct{})
			readers = append(readers, reader)
			go func() {
				defer close(reader)
				for range packets {
					heard.Add(1)
				}
			}()
			// A deliberately stalled browser must be dropped after its bounded buffer.
			_, slowRelease, e := manager.Monitor(id, channel)
			if e != nil {
				t.Fatal(e)
			}
			releases = append(releases, slowRelease)
			mode := "sequential"
			if rounds%3 == 0 {
				mode = "repeat_one"
			}
			if e = manager.Control(id, channel, PlaybackCommand{Action: "mode", Mode: mode}); e != nil {
				t.Fatal(e)
			}
			settings := PlaybackSettings{PreloadCount: []int{1, 3, 5}[rounds%3], CrossfadeEnabled: true, CrossfadeSeconds: []int{0, 1, 5, 12}[rounds%4]}
			manager.UpdatePlaybackSettings(id, settings)
			tracks := []Track{preloadItem("1").Track, preloadItem("0").Track, preloadItem("4").Track, preloadItem("5").Track}
			if rounds%4 == 0 {
				tracks = []Track{preloadItem("1").Track, preloadItem("3").Track}
			}
			if e = manager.Enqueue(id, channel, tracks, "soak"); e != nil {
				t.Fatal(e)
			}
		}
		// Enough audio to exercise slow subscribers and, on sequential rounds, the
		// next-song handoff. Every fourth round cancels an active next preparation.
		if rounds%4 == 0 {
			wait(func() bool { return sent.Load()-before >= 100 })
		} else {
			wait(func() bool { return sent.Load()-before >= 340 })
		}
		for channel := int64(1); channel <= 2; channel++ {
			id := strconv.FormatInt(channel, 10)
			p := manager.Playback(id, 0)
			if p.Error != "" {
				t.Fatal(p.Error)
			}
			if err := manager.Control(id, channel, PlaybackCommand{Action: "stop"}); err != nil {
				t.Fatal(err)
			}
		}
		for _, release := range releases {
			release()
			release()
		}
		for _, done := range readers {
			<-done
		}
		wait(func() bool {
			for id, r := range manager.runs {
				if manager.Playback(id, 0).State != "idle" {
					return false
				}
				r.mu.Lock()
				busy := len(r.prefetch) != 0 || len(r.monitors) != 0 || r.playback.Incoming != nil
				r.mu.Unlock()
				if busy {
					return false
				}
			}
			files, _ := os.ReadDir(m.Directory)
			return len(files) == 0 && len(m.prepare) == 0 && len(m.background) == 0 && len(m.playing) == 0
		})
		// Close idle test HTTP sockets so idle samples compare retained application
		// state rather than transport keepalive timers at different points in time.
		m.Close()
		s := measure()
		if rounds == 3 {
			baseline = s
		}
		if rounds >= 3 {
			peak.heap = max(peak.heap, s.heap)
			peak.goroutines = max(peak.goroutines, s.goroutines)
			peak.fds = max(peak.fds, s.fds)
			if s.heap > baseline.heap+2*1024*1024 || s.goroutines > baseline.goroutines+4 || s.fds > baseline.fds+4 {
				t.Fatalf("retained resources growing: baseline=%+v sample=%+v round=%d", baseline, s, rounds)
			}
		}
		if rounds%5 == 0 {
			t.Logf("elapsed=%s rounds=%d sent=%d heard=%d heap=%d goroutines=%d fds=%d cache=0 crossfade_churn=true", time.Since(start).Round(time.Second), rounds, sent.Load(), heard.Load(), s.heap, s.goroutines, s.fds)
		}
	}
	if rounds < 3 || heard.Load() == 0 {
		t.Fatal("insufficient playback cycles")
	}
	cancel()
	for _, done := range completed {
		<-done
	}
	final := measure()
	t.Log(fmt.Sprintf("result elapsed=%s rounds=%d packets=%d preview_packets=%d baseline=%+v peak=%+v final=%+v", time.Since(start).Round(time.Second), rounds, sent.Load(), heard.Load(), baseline, peak, final))
}
