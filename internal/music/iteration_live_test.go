package music

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Explicit opt-in: public music downloads only; never sends audio to TeamSpeak.
func TestIterationLiveRequestedSpotify(t *testing.T) {
	if os.Getenv("TSAIO_TEST_ITERATION_SPOTIFY") != "1" {
		t.Skip("opt-in public source check")
	}
	c := NewCatalog()
	c.Proxy = "http://127.0.0.1:1080"
	c.YTDLP = "/opt/TS-AIO/dist/tools/yt-dlp"
	c.JSRuntime = "node:/usr/bin/node"
	tracks := []Track{
		{Reference: Reference{Provider: "spotify", Kind: "track", ID: "5oz8r0saXBbQcu7anlDEQx"}, Title: "The king(WITH ZOMBIE)", Artists: []string{"Paperman"}, DurationMS: 166655},
		{Reference: Reference{Provider: "spotify", Kind: "track", ID: "5kmHmUhwBsKfzoHP8hoLXI"}, Title: "The king(WITH ZOMBIE slow）", Artists: []string{"Paperman"}, DurationMS: 193877},
		{Reference: Reference{Provider: "spotify", Kind: "track", ID: "6skvSjS2loTb1wi6h7wA9T"}, Title: "Enchanting Stranger", Artists: []string{"Forza Horizon", "Milk Talk"}, DurationMS: 251600},
	}
	dir, err := os.MkdirTemp("/opt/TS-AIO/.cache", "source-check-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	m, err := NewMedia(filepath.Join(dir, "audio"), "/usr/bin/ffmpeg", func() *Catalog { return c })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, track := range tracks {
		t.Run(track.Title, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			ctx = withPreparationProgress(ctx, func(stage string) { t.Log(stage) })
			path, level, actual, err := m.Prepare(ctx, track.Reference, track.DurationMS, track)
			if err != nil {
				t.Error(err)
				return
			}
			defer os.Remove(path)
			info, _ := os.Stat(path)
			t.Logf("complete source=%s title=%s duration_ms=%d bytes=%d", actual.Reference.Provider, actual.Title, level.DurationMS, info.Size())
		})
	}
}
