package music

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	"ts-aio/internal/audio"
)

func TestPlaybackQueueControlsAndDownloadCleanup(t *testing.T) {
	control, _ := audio.NewControl(50)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &botRun{status: BotStatus{State: "connected", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), trackCancel: cancel, playback: Playback{State: "playing", Mode: "sequential"}}
	manager := &Bots{runs: map[string]*botRun{"bot": run}}
	tracks := []Track{{Title: "one"}, {Title: "two"}, {Title: "three"}}
	if e := manager.Enqueue("bot", 2, tracks, "owner"); e == nil {
		t.Fatal("wrong channel accepted")
	}
	if e := manager.Enqueue("bot", 1, tracks, "owner"); e != nil {
		t.Fatal(e)
	}
	snapshot := manager.Playback("bot", 0)
	snapshot.Queue[0].Track.Title = "mutated"
	if manager.Playback("bot", 0).Queue[0].Track.Title != "one" {
		t.Fatal("snapshot mutated runtime")
	}
	first := snapshot.Queue[0].ID
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "move", TrackID: first, Position: 2}); e != nil {
		t.Fatal(e)
	}
	if manager.Playback("bot", 0).Queue[2].Track.Title != "one" {
		t.Fatal("move failed")
	}
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "move", TrackID: first, TargetID: snapshot.Queue[1].ID}); e != nil || manager.Playback("bot", 0).Queue[0].ID != first {
		t.Fatal("anchored move", e)
	}
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "move", TrackID: first, TargetID: "removed"}); e == nil {
		t.Fatal("stale target accepted")
	}
	run.rememberTrackLocked(QueueTrack{ID: "previous", Track: Track{Title: "previous"}})
	run.playback.Current = &QueueTrack{ID: "current", Track: Track{Title: "current"}}
	if !manager.Playback("bot", 0).CanPrevious {
		t.Fatal("history missing")
	}
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "previous"}); e != nil {
		t.Fatal(e)
	}
	if run.playback.Queue[0].ID != "previous" || run.playback.Queue[2].ID != "current" || !run.skipHistory {
		t.Fatal("previous lost current track or fair order")
	}
	run.playback.Mode = "shuffle"
	if run.nextIndexLocked() != 0 {
		t.Fatal("shuffle ignored explicit previous")
	}
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "pause"}); e != nil || !manager.Playback("bot", 0).Paused {
		t.Fatal(e)
	}
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "volume", Volume: 101}); e == nil {
		t.Fatal("invalid volume")
	}
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "volume", Volume: 25}); e != nil || control.Volume() != 25 {
		t.Fatal(e)
	}
	if e := manager.Control("bot", 1, PlaybackCommand{Action: "stop"}); e != nil || ctx.Err() == nil || manager.Playback("bot", 0).Total != 0 {
		t.Fatal("stop did not clear and cancel", e)
	}
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "::1", "::ffff:192.168.1.1", "fe80::1"} {
		if publicAudioIP(netip.MustParseAddr(raw)) {
			t.Fatal("private audio allowed", raw)
		}
	}
	directory := t.TempDir()
	media, e := NewMedia(directory, "", nil)
	if e != nil {
		t.Fatal(e)
	}
	defer media.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/truncated" {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, "short")
			return
		}
		io.WriteString(w, "audio-test")
	}))
	defer server.Close()
	if _, e = media.download(context.Background(), AudioSource{URL: server.URL}); e == nil {
		t.Fatal("private network fetch allowed")
	}
	media.client = server.Client() // Explicit local test transport only; production uses pinned public IPs.
	if _, e = media.download(context.Background(), AudioSource{URL: server.URL + "/truncated"}); e == nil {
		t.Fatal("truncated body accepted")
	}
	files, _ := os.ReadDir(directory)
	if len(files) != 0 {
		t.Fatal("partial download leaked", files)
	}
	path, e := media.download(context.Background(), AudioSource{URL: server.URL})
	if e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(path)
	if e != nil || string(b) != "audio-test" {
		t.Fatal(string(b), e)
	}
	os.Remove(path)
}

func TestMediaRetriesTruncatedDownload(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Content-Length", "100")
			w.Write([]byte("partial"))
			return
		}
		w.Write([]byte("complete audio"))
	}))
	defer server.Close()
	m, e := NewMedia(t.TempDir(), "", nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	m.client = server.Client()
	path, e := m.download(context.Background(), AudioSource{URL: server.URL})
	if e != nil {
		t.Fatal(e)
	}
	data, e := os.ReadFile(path)
	if e != nil || string(data) != "complete audio" || attempts != 2 {
		t.Fatalf("%q attempts=%d %v", data, attempts, e)
	}
	entries, _ := os.ReadDir(m.Directory)
	if len(entries) != 1 {
		t.Fatal("partial cache leaked")
	}
}

func TestMediaRangeDownload(t *testing.T) {
	data := strings.Repeat("audio", 150000)
	for _, mutate := range []bool{false, true} {
		c := NewCatalog()
		c.Proxy = "direct"
		m, e := NewMedia(t.TempDir(), "", func() *Catalog { return c })
		if e != nil {
			t.Fatal(e)
		}
		offsets := []int64{}
		interrupted := false
		m.client = &http.Client{Transport: testRoundTripper(func(r *http.Request) (*http.Response, error) {
			var start, end int64
			if _, e := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); e != nil {
				t.Fatal(e)
			}
			offsets = append(offsets, start)
			end = min(end, int64(len(data))-1)
			etag := `"one"`
			if start > 0 && mutate {
				etag = `"two"`
			}
			if start > 0 && r.Header.Get("If-Range") != `"one"` {
				t.Fatal("missing range validator")
			}
			body := data[start : end+1]
			if start > 0 && !interrupted && !mutate {
				body = body[:10]
				interrupted = true
			}
			return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", start, end, len(data))}, "Etag": {etag}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		path, e := m.download(context.Background(), AudioSource{URL: "https://rr1.googlevideo.com/file", Provider: "youtube"})
		if mutate {
			if e == nil {
				t.Fatal("accepted changed audio")
			}
			entries, _ := os.ReadDir(m.Directory)
			if len(entries) != 0 {
				t.Fatal("failed range cache leaked")
			}
		} else {
			if e != nil {
				t.Fatal(e)
			}
			got, e := os.ReadFile(path)
			if e != nil || string(got) != data {
				t.Fatal("range data corrupted", e)
			}
			if len(offsets) != 3 || offsets[0] != 0 || offsets[1] != 512<<10 || offsets[2] != 512<<10 {
				t.Fatal("did not resume interrupted range", offsets)
			}
		}
		m.Close()
	}
}
