package music

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLiveMusicPrepare(t *testing.T) {
	source := os.Getenv("TSAIO_TEST_MUSIC_SOURCE")
	if source == "" {
		t.Skip("explicit provider:track reference required for live provider test")
	}
	parts := strings.SplitN(source, ":", 2)
	if len(parts) != 2 {
		t.Fatal("expected provider:id")
	}
	ref, e := Identify(parts[1], parts[0], "track")
	if e != nil {
		t.Fatal(e)
	}
	catalog := NewCatalog()
	media, e := NewMedia(t.TempDir(), "", func() *Catalog { return catalog })
	if e != nil {
		t.Fatal(e)
	}
	defer media.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	collection, e := catalog.Read(ctx, ref)
	if e != nil || len(collection.Tracks) != 1 {
		t.Fatal("track metadata", e)
	}
	track := collection.Tracks[0]
	t.Logf("title=%q expected_ms=%d", track.Title, track.DurationMS)
	path, loudness, actual, e := media.Prepare(ctx, ref, track.DurationMS)
	if e != nil {
		t.Fatal(e)
	}
	defer os.Remove(path)
	if actual != nil {
		t.Logf("actual_source=%s title=%q url=%s", actual.Reference.Provider, actual.Title, actual.Reference.URL)
	}
	info, e := os.Stat(path)
	if e != nil || info.Size() == 0 {
		t.Fatal("empty media", e)
	}
	t.Logf("provider=%s bytes=%d decoded_ms=%d LUFS=%.2f peakDB=%.2f gainDB=%.2f", ref.Provider, info.Size(), loudness.DurationMS, loudness.IntegratedLUFS, loudness.TruePeakDB, loudness.GainDB)
}
