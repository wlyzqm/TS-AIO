package music

import (
	"context"
	"github.com/AynaLivePlayer/miaosic"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"ts-aio/internal/toolpath"
)

func TestDecodedTrackCompleteness(t *testing.T) {
	for _, row := range []struct {
		decoded, expected int64
		complete          bool
	}{
		{30000, 223000, false}, {180000, 223000, false}, {221500, 223000, true}, {245000, 244000, true}, {0, 0, false}, {150000, 0, true},
	} {
		if got := completeDuration(row.decoded, row.expected); got != row.complete {
			t.Errorf("decoded=%d expected=%d: complete=%t", row.decoded, row.expected, got)
		}
	}
}

// Only audio, metadata and context methods are used by this controlled provider.
type durationProvider struct {
	miaosic.MediaProvider
	source string
}

func (p *durationProvider) SetContext(context.Context) {}
func (p *durationProvider) GetMediaInfo(meta miaosic.MetaData) (miaosic.MediaInfo, error) {
	return miaosic.MediaInfo{Meta: meta, Title: "Expected full track", DurationMS: 60000}, nil
}
func (p *durationProvider) GetMediaUrl(miaosic.MetaData, miaosic.Quality) ([]miaosic.MediaUrl, error) {
	return []miaosic.MediaUrl{{Url: p.source}}, nil
}

func TestPrepareRejectsShortFileAndCleansCache(t *testing.T) {
	ffmpeg := toolpath.Find("ffmpeg")
	if ffmpeg == "" {
		t.Skip("requires FFmpeg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	source := filepath.Join(t.TempDir(), "one-second.wav")
	if output, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-threads", "1", source).CombinedOutput(); err != nil {
		t.Fatalf("fixture audio: %v %s", err, output)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, source) }))
	defer server.Close()
	catalog := &Catalog{domestic: map[string]*domesticProvider{"qq": {api: &durationProvider{source: server.URL}, gate: make(chan struct{}, 1)}}}
	if err := catalog.SetSourcePolicy(SourcePolicy{SearchOrder: []string{"qq"}, SpotifyOrder: []string{"qq"}}); err != nil {
		t.Fatal(err)
	}
	media, err := NewMedia(t.TempDir(), ffmpeg, func() *Catalog { return catalog })
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	media.client = server.Client()
	ref := Reference{Provider: "qq", Kind: "track", ID: "003joRpF3wA7e8"}
	for _, expected := range []int64{60000, 0} {
		path, _, _, err := media.Prepare(ctx, ref, expected)
		if err == nil || path != "" || !strings.Contains(err.Error(), "时长短于") {
			t.Fatalf("short file accepted: %q %v", path, err)
		}
		entries, err := os.ReadDir(media.Directory)
		if err != nil || len(entries) != 0 {
			t.Fatalf("rejected file retained: %v %v", entries, err)
		}
	}
	path, measured, _, err := media.Prepare(ctx, ref, 1000)
	if err != nil || path == "" || measured.DurationMS != 1000 {
		t.Fatalf("complete file rejected: %q %+v %v", path, measured, err)
	}
	os.Remove(path)
}
