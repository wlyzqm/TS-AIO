package music

import (
	"context"
	"github.com/AynaLivePlayer/miaosic"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"ts-aio/internal/toolpath"
)

type matchingProvider struct {
	durationProvider
	provider, id string
}

func (p *matchingProvider) Search(string, int, int) ([]miaosic.MediaInfo, error) {
	return []miaosic.MediaInfo{{Meta: miaosic.NewMetaData(p.provider, p.id), Title: "Test Song", Artists: []string{"Test Artist"}, DurationMS: 5000}}, nil
}

func TestSpotifyDomesticFullFileFallback(t *testing.T) {
	ffmpeg := toolpath.Find("ffmpeg")
	if ffmpeg == "" {
		t.Skip("FFmpeg required")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, pair := range []struct{ name, duration string }{{"short", "1"}, {"full", "5"}} {
		if out, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration="+pair.duration, "-threads", "1", filepath.Join(dir, pair.name+".wav")).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	server := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer server.Close()
	c := NewCatalog()
	c.YTDLP = filepath.Join(dir, "must-not-start-youtube")
	c.spotify.token = "test"
	c.spotify.expires = time.Now().Add(time.Hour)
	c.spotify.hashes = map[string]string{"queryTrack": "test"}
	c.spotify.client.Transport = testRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"data":{"trackUnion":{"__typename":"Track","id":"0VjIjW4GlUZAMYd2vXMi3b","uri":"spotify:track:0VjIjW4GlUZAMYd2vXMi3b","name":"Test Song","duration":{"totalMilliseconds":5000},"artists":{"items":[{"profile":{"name":"Test Artist"}}]}}}}`))}, nil
	})
	c.domestic = map[string]*domesticProvider{
		"kuwo": {api: &matchingProvider{durationProvider: durationProvider{source: server.URL + "/short.wav"}, provider: "kuwo", id: "123"}, gate: make(chan struct{}, 1)},
		"qq":   {api: &matchingProvider{durationProvider: durationProvider{source: server.URL + "/full.wav"}, provider: "qq", id: "003joRpF3wA7e8"}, gate: make(chan struct{}, 1)},
	}
	m, err := NewMedia(t.TempDir(), ffmpeg, func() *Catalog { return c })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.client = server.Client()
	path, loudness, actual, err := m.Prepare(ctx, Reference{Provider: "spotify", Kind: "track", ID: "0VjIjW4GlUZAMYd2vXMi3b"}, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	if actual == nil || actual.Reference.Provider != "qq" || loudness.DurationMS != 5000 {
		t.Fatalf("wrong matched full source: %+v %+v", actual, loudness)
	}
	files, err := os.ReadDir(m.Directory)
	if err != nil || len(files) != 1 {
		t.Fatal("preview cache leaked", files, err)
	}
	// Native requests now share the full-file rejection and fallback pipeline.
	os.Remove(path)
	original := Track{Reference: Reference{Provider: "kuwo", Kind: "track", ID: "123"}, Title: "Test Song", Artists: []string{"Test Artist"}, DurationMS: 5000}
	path, _, actual, err = m.Prepare(ctx, original.Reference, original.DurationMS, original)
	if err != nil || actual == nil || actual.Reference.Provider != "qq" {
		t.Fatalf("native short file did not fall back: actual=%+v err=%v", actual, err)
	}
	if runtime.GOOS == "windows" {
		return
	} // Unix extractor stand-in; domestic check above is portable.
	os.Remove(path)
	c.domestic = map[string]*domesticProvider{}
	c.Proxy = "direct"
	c.YTDLP = filepath.Join(dir, "extractor")
	script := `#!/bin/sh
case "$*" in
 *ytsearch*) printf '%s' '{"entries":[{"id":"jNQXAC9IVRw","title":"Test Song","artist":"Test Artist","duration":5}]}' ;;
 *) printf '%s' '{"url":"https://rr1.googlevideo.com/full","protocol":"https","format_id":"251","acodec":"opus","vcodec":"none"}' ;;
esac
`
	if err := os.WriteFile(c.YTDLP, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m.client = &http.Client{Transport: testRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "rr1.googlevideo.com" {
			t.Errorf("unexpected audio destination %s", r.URL.Host)
		}
		file, err := os.Open(filepath.Join(dir, "full.wav"))
		if err != nil {
			return nil, err
		}
		info, _ := file.Stat()
		return &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: info.Size(), Body: file}, nil
	})}
	path, _, actual, err = m.Prepare(ctx, Reference{Provider: "spotify", Kind: "track", ID: "0VjIjW4GlUZAMYd2vXMi3b"}, 5000)
	if err != nil {
		t.Fatal("YouTube fallback", err)
	}
	defer os.Remove(path)
	if actual == nil || actual.Reference.Provider != "youtube" {
		t.Fatal("missing fallback attribution", actual)
	}
}
