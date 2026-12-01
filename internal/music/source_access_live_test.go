package music

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// Explicit anonymous audit; it downloads samples and never joins/sends to TS.
func TestLiveSourceAccess(t *testing.T) {
	if os.Getenv("TSAIO_TEST_SOURCE_ACCESS") != "1" {
		t.Skip("opt-in source audit")
	}
	c := NewCatalog()
	c.Proxy = "http://127.0.0.1:1080"
	c.YTDLP = "/opt/TS-AIO/dist/tools/yt-dlp"
	c.JSRuntime = "node:/usr/bin/node"
	dir, err := os.MkdirTemp("/opt/TS-AIO/.cache", "access-audit-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	m, err := NewMedia(dir, "/usr/bin/ffmpeg", func() *Catalog { return c })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	samples := []struct {
		provider, id string
		restricted   bool
	}{
		{"kuwo", "228908", false}, {"qq", "003joRpF3wA7e8", false}, {"kugou", "12a5e03aa5d8b3924d6e5fff7682aa3a", false},
		{"youtube", "jNQXAC9IVRw", false}, {"youtube_music", "jNQXAC9IVRw", false}, {"soundcloud", "forss/flickermood", false}, {"spotify", "5oz8r0saXBbQcu7anlDEQx", false},
		{"qq", "0039MnYb0qxYhV", true}, {"kugou", "8909e1809908cd8e3bf6cf85d98b93f0", true},
	}
	for _, sample := range samples {
		row := map[string]any{"provider": sample.provider, "id": sample.id, "restricted_sample": sample.restricted, "user_login": false}
		started := time.Now()
		func() {
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()
			ref := Reference{Provider: sample.provider, Kind: "track", ID: sample.id}
			collection, e := c.Read(ctx, ref)
			if e != nil {
				row["stage"] = "metadata"
				row["error"] = e.Error()
				return
			}
			if len(collection.Tracks) != 1 {
				row["error"] = "unexpected track count"
				return
			}
			track := collection.Tracks[0]
			row["title"] = track.Title
			row["expected_ms"] = track.DurationMS
			if sample.restricted {
				sources, e := c.Audio(ctx, ref)
				row["source_count"] = len(sources)
				if e != nil {
					row["error"] = e.Error()
				}
				row["stage"] = "audio_url_only"
				return
			}
			path, level, actual, e := m.Prepare(ctx, ref, track.DurationMS, track)
			if e != nil {
				row["stage"] = "prepare"
				row["error"] = e.Error()
				return
			}
			defer os.Remove(path)
			info, _ := os.Stat(path)
			row["stage"] = "complete_decode"
			row["bytes"] = info.Size()
			row["decoded_ms"] = level.DurationMS
			if actual != nil {
				row["actual_source"] = actual.Reference.Provider
			}
		}()
		row["seconds"] = time.Since(started).Seconds()
		data, _ := json.Marshal(row)
		t.Log(string(data))
	}
}
