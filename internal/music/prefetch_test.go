package music

import (
	"context"
	"github.com/AynaLivePlayer/miaosic"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"ts-aio/internal/audio"
	"ts-aio/internal/toolpath"
)

type preloadProvider struct{ durationProvider }

func (p *preloadProvider) GetMediaUrl(meta miaosic.MetaData, _ miaosic.Quality) ([]miaosic.MediaUrl, error) {
	return []miaosic.MediaUrl{{Url: p.source + "/" + meta.Identifier}}, nil
}
func preloadFixture(t *testing.T) (*Media, *[6]atomic.Int32, chan struct{}, chan struct{}) {
	t.Helper()
	ffmpeg := toolpath.Find("ffmpeg")
	if ffmpeg == "" {
		t.Skip("FFmpeg required")
	}
	dir := t.TempDir()
	for _, item := range []struct{ id, duration string }{{"1", "3"}, {"3", "1"}, {"4", "1"}, {"5", "1"}} {
		if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration="+item.duration, "-threads", "1", filepath.Join(dir, item.id+".wav")).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	counts := new([6]atomic.Int32)
	started, canceled := make(chan struct{}, 4), make(chan struct{}, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if id < 1 || id > 5 {
			http.NotFound(w, r)
			return
		}
		counts[id].Add(1)
		if id == 2 {
			started <- struct{}{}
			<-r.Context().Done()
			canceled <- struct{}{}
			return
		}
		if id == 3 {
			select {
			case <-time.After(1500 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		http.ServeFile(w, r, filepath.Join(dir, strconv.Itoa(id)+".wav"))
	}))
	t.Cleanup(server.Close)
	c := &Catalog{domestic: map[string]*domesticProvider{"kuwo": {api: &preloadProvider{durationProvider{source: server.URL}}, gate: make(chan struct{}, 1)}}}
	// These scheduler fixtures deliberately expose only one controlled provider.
	if err := c.SetSourcePolicy(SourcePolicy{SearchOrder: []string{"kuwo"}, SpotifyOrder: []string{"kuwo"}}); err != nil {
		t.Fatal(err)
	}
	m, err := NewMedia(t.TempDir(), ffmpeg, func() *Catalog { return c })
	if err != nil {
		t.Fatal(err)
	}
	m.client = server.Client()
	t.Cleanup(m.Close)
	return m, counts, started, canceled
}
func preloadItem(id string) QueueTrack {
	duration := int64(1000)
	if id == "1" {
		duration = 3000
	}
	return QueueTrack{ID: id, Track: Track{Reference: Reference{Provider: "kuwo", Kind: "track", ID: id}, Title: id, DurationMS: duration}}
}
func waitPreload(t *testing.T, r *botRun, id string) *prefetchJob {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		var j *prefetchJob
		for _, candidate := range r.prefetch {
			if candidate.item.ID == id {
				j = candidate
				break
			}
		}
		r.mu.Unlock()
		if j != nil && j.item.ID == id {
			select {
			case <-j.done:
				if j.err != nil {
					t.Fatal(j.err)
				}
				return j
			default:
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("preload not ready")
	return nil
}

func TestMultiplePreloadsSkipUnavailableAndRelease(t *testing.T) {
	m, counts, _, _ := preloadFixture(t)
	current := preloadItem("1")
	r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 3}},
		status: BotStatus{State: "connected", ChannelID: 1}, prefetchWake: make(chan struct{}, 1),
		playback: Playback{State: "playing", Mode: "sequential", Current: &current, Queue: []QueueTrack{preloadItem("0"), preloadItem("3"), preloadItem("4"), preloadItem("5")}}}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); r.prefetchLoop(ctx, m) }()
	defer func() { cancel(); <-done }()
	for _, id := range []string{"3", "4", "5"} {
		waitPreload(t, r, id)
	}
	r.mu.Lock()
	if len(r.prefetch) != 3 || len(r.playback.Queue) != 3 || len(r.playback.Skipped) != 1 || r.playback.Skipped[0].Title != "0" || r.playback.Current.ID != "1" {
		r.mu.Unlock()
		t.Fatal("failed source blocked prepared successors or current playback")
	}
	r.mu.Unlock()
	manager := Bots{runs: map[string]*botRun{"bot": r}}
	waitFiles := func(want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			files, _ := os.ReadDir(m.Directory)
			if len(files) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("cache did not shrink", want)
	}
	waitFiles(3)
	manager.UpdatePlaybackSettings("bot", PlaybackSettings{PreloadCount: 1})
	waitFiles(1)
	manager.UpdatePlaybackSettings("bot", PlaybackSettings{PreloadCount: 0})
	waitFiles(0)
	for _, id := range []int{3, 4, 5} {
		if counts[id].Load() != 1 {
			t.Fatal("prepared track downloaded repeatedly", id, counts[id].Load())
		}
	}
	cancel()
	<-done
	if len(m.background) != 0 || len(m.prepare) != 0 {
		t.Fatal("preload slots leaked")
	}
	t.Log("three ready files; unavailable source skipped; reduce 3→1→0 reclaims disk; each successor fetched once")
}

func TestUnavailableForegroundContinuesAndFailedRepeatEnds(t *testing.T) {
	for _, next := range []bool{true, false} {
		t.Run(strconv.FormatBool(next), func(t *testing.T) {
			m, _, _, _ := preloadFixture(t)
			control, _ := audio.NewControl(50)
			r := &botRun{status: BotStatus{State: "connected", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: "repeat_all"}}
			manager := Bots{runs: map[string]*botRun{"bot": r}}
			tracks := []Track{preloadItem("0").Track}
			if next {
				tracks = append(tracks, preloadItem("4").Track)
			}
			if e := manager.Enqueue("bot", 1, tracks, "test"); e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			done := make(chan struct{})
			sent := 0
			go func() {
				defer close(done)
				r.playLoop(ctx, m, func([]byte) error {
					sent++
					if sent == 10 {
						cancel()
					}
					return nil
				})
			}()
			if !next {
				deadline := time.Now().Add(4 * time.Second)
				for time.Now().Before(deadline) {
					p := manager.Playback("bot", 0)
					if p.State == "idle" && len(p.Skipped) == 1 {
						cancel()
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			<-done
			p := manager.Playback("bot", 0)
			if len(p.Skipped) != 1 || (next && sent != 10) || (!next && (sent != 0 || p.Total != 0)) {
				t.Fatal("failed source progression", p, sent)
			}
		})
	}
}

func TestPlaybackAutostartPreloadAndRepeatReuse(t *testing.T) {
	for _, mode := range []string{"sequential", "repeat_one"} {
		t.Run(mode, func(t *testing.T) {
			m, counts, _, _ := preloadFixture(t)
			control, _ := audio.NewControl(50)
			r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 1}}, status: BotStatus{State: "connected", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: mode}}
			manager := &Bots{runs: map[string]*botRun{"bot": r}}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			first, second := preloadItem("1"), preloadItem("3")
			tracks := []Track{first.Track}
			if mode == "sequential" {
				tracks = append(tracks, second.Track)
			}
			if err := manager.Enqueue("bot", 1, tracks, "test"); err != nil {
				t.Fatal(err)
			}
			var sent, secondSent int
			var ready bool
			var lastFirst, gap time.Time
			done := make(chan struct{})
			go func() {
				defer close(done)
				r.playLoop(ctx, m, func([]byte) error {
					sent++
					if r.playback.Current.Track.Reference.ID == "1" {
						lastFirst = time.Now()
						if len(r.prefetch) > 0 {
							select {
							case <-r.prefetch[0].done:
								ready = r.prefetch[0].err == nil
							default:
							}
						}
					} else {
						secondSent++
						if secondSent == 1 {
							gap = time.Now()
						}
					}
					if mode == "sequential" && secondSent == 10 || mode == "repeat_one" && sent == 160 {
						cancel()
					}
					return nil
				})
			}()
			<-done
			if counts[1].Load() != 1 {
				t.Fatal("current/repeat file downloaded again", counts[1].Load())
			}
			if mode == "sequential" {
				if !ready || secondSent != 10 || counts[3].Load() != 1 {
					t.Fatalf("preload handoff failed: ready=%t next_frames=%d downloads=%d", ready, secondSent, counts[3].Load())
				}
				t.Logf("next-song gap=%d ms; artificial download delay=1500 ms", gap.Sub(lastFirst).Milliseconds())
			} else if sent != 160 {
				t.Fatal("repeat did not start automatically", sent)
			}
			if files, _ := os.ReadDir(m.Directory); len(files) != 0 {
				t.Fatal("stop leaked cache", files)
			}
		})
	}
}

func TestPrefetchQueueChangeAndForegroundPriority(t *testing.T) {
	for _, action := range []string{"queue-change", "foreground"} {
		t.Run(action, func(t *testing.T) {
			m, _, started, canceled := preloadFixture(t)
			current, next := preloadItem("1"), preloadItem("2")
			r := &botRun{config: BotConfig{PlaybackSettings: PlaybackSettings{PreloadCount: 1}}, status: BotStatus{State: "connected", ChannelID: 1}, prefetchWake: make(chan struct{}, 1), playback: Playback{State: "playing", Mode: "sequential", Current: &current, Queue: []QueueTrack{next}}}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); r.prefetchLoop(ctx, m) }()
			defer func() { cancel(); <-done }()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("slow preload not started")
			}
			if action == "queue-change" {
				r.mu.Lock()
				r.playback.Queue = []QueueTrack{preloadItem("3")}
				r.wakePrefetchLocked()
				r.mu.Unlock()
				job := waitPreload(t, r, "3")
				r.mu.Lock()
				r.playback.Current = nil
				want := r.plannedPrefetchLocked()
				r.prefetch = nil
				r.playback.State = "preparing"
				r.mu.Unlock()
				if len(want) != 1 || want[0].ID != "3" {
					t.Fatal("ready track lost at end-of-song")
				}
				cancel()
				<-done
				if _, err := os.Stat(job.media.path); err != nil {
					t.Fatal("handed-off file removed", err)
				}
				job.discard()
			} else {
				start := time.Now()
				track := preloadItem("3").Track
				path, _, _, err := m.Prepare(ctx, track.Reference, track.DurationMS)
				if err != nil {
					t.Fatal(err)
				}
				os.Remove(path)
				if time.Since(start) > 4*time.Second {
					t.Fatal("foreground blocked behind slow preload")
				}
				cancel()
				<-done
			}
			select {
			case <-canceled:
			default:
				t.Fatal("obsolete download still running")
			}
			if files, _ := os.ReadDir(m.Directory); len(files) != 0 {
				t.Fatal("canceled preload leaked files", files)
			}
		})
	}
}
