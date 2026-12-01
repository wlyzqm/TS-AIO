package music

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExtractedCatalog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in requires Unix; Windows build checked separately")
	}
	dir := t.TempDir()
	for _, name := range []string{"node", "deno"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := filepath.Join(dir, "extractor")
	fixture := filepath.Join(dir, "result.json")
	args := filepath.Join(dir, "args")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+args+"'\ncat '"+fixture+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := NewCatalog()
	c.YTDLP = script
	c.Proxy = "direct"
	c.ExtractDirectory = filepath.Join(dir, "jobs")
	if err := os.Mkdir(c.ExtractDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(fixture, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	write(`{"title":"Example list","playlist_count":2,"entries":[{"id":"jNQXAC9IVRw","title":"First","uploader":"Artist","duration":19},{"id":"dQw4w9WgXcQ","title":"Second"}]}`)
	ref := Reference{Provider: "youtube_music", Kind: "playlist", ID: "PLtest", URL: "http://127.0.0.1/never-use-user-url"}
	list, err := c.Read(ctx, ref)
	if err != nil || !list.Complete || list.Total != 2 || list.Tracks[0].DurationMS != 19000 || list.Tracks[0].Reference.Provider != "youtube_music" {
		t.Fatalf("%+v %v", list, err)
	}
	flags, _ := os.ReadFile(args)
	if !strings.Contains(string(flags), "--js-runtimes\nnode:"+filepath.Join(dir, "node")+"\n") {
		t.Fatalf("Node runtime was not preferred: %s", flags)
	}
	if strings.Contains(string(flags), "127.0.0.1") || !strings.HasSuffix(string(flags), "--\nhttps://music.youtube.com/playlist?list=PLtest\n") {
		t.Fatalf("unsafe arguments: %s", flags)
	}
	write(`{"title":"Partial","playlist_count":3,"entries":[{"id":"jNQXAC9IVRw","title":"First"}]}`)
	if _, err = c.Read(ctx, ref); err == nil {
		t.Fatal("silently accepted partial playlist")
	}
	write(`{"entries":[{"id":"293","title":"Flickermood","url":"https://soundcloud.com/forss/flickermood"}]}`)
	tracks, err := c.Search(ctx, "soundcloud", "sound ; $(touch BAD)", 2)
	if err != nil || len(tracks) != 1 || tracks[0].Reference.ID != "forss/flickermood" {
		t.Fatalf("%+v %v", tracks, err)
	}
	flags, _ = os.ReadFile(args)
	if !strings.Contains(string(flags), "21:40\n") || !strings.Contains(string(flags), "scsearch40:sound ; $(touch BAD)\n") {
		t.Fatalf("bad search arguments %s", flags)
	}
	write(`{"url":"https://audio.example/full","protocol":"https","format_id":"251","acodec":"opus","vcodec":"none"}`)
	ref = Reference{Provider: "youtube", Kind: "track", ID: "jNQXAC9IVRw"}
	sources, err := c.Audio(ctx, ref)
	if err != nil || len(sources) != 1 || sources[0].Provider != "youtube" {
		t.Fatalf("%+v %v", sources, err)
	}
	for _, data := range []string{`{"url":"https://audio.example/preview","protocol":"https","format_id":"mp3_preview","vcodec":"none"}`, `{"url":"https://audio.example/playlist.m3u8","protocol":"m3u8_native","format_id":"hls","vcodec":"none"}`, `{"url":"https://audio.example/live","protocol":"https","format_id":"251","vcodec":"none","live_status":"is_live"}`} {
		write(data)
		if _, err = c.Audio(ctx, ref); err == nil {
			t.Fatal("accepted preview, manifest or live source")
		}
	}
	for _, id := range []string{"artist//song", "artist/song/extra", "artist/../song", "artist/song?x=y", "artist/song#fragment"} {
		if _, err := Identify(id, "soundcloud", "track"); err == nil {
			t.Fatalf("accepted invalid SoundCloud path %q", id)
		}
	}
	for _, raw := range []string{"http://127.0.0.1/file", "http://169.254.169.254/latest", "https://googlevideo.com.evil.test/file", "https://evil.test/file", "https://user:pass@cf-media.sndcdn.com/file"} {
		u, _ := url.Parse(raw)
		if foreignAudioURL(u) == nil {
			t.Fatalf("accepted untrusted CDN %s", raw)
		}
	}
	for _, raw := range []string{"https://rr1.googlevideo.com/file", "https://cf-media.sndcdn.com/file"} {
		u, _ := url.Parse(raw)
		if foreignAudioURL(u) != nil {
			t.Fatal("rejected platform CDN")
		}
	}

	// A hung extractor and its child must not hold the shared slot after cancellation.
	if err := os.WriteFile(script, []byte("#!/bin/sh\nmkdir \"$TMPDIR/_MEIfixture\"\necho work > \"$TMPDIR/_MEIfixture/file\"\nsleep 60 &\nwait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err = c.Audio(deadline, ref); err == nil || time.Since(start) > 2*time.Second || len(c.extractGate) != 0 {
		t.Fatalf("cancellation failed: %v", err)
	}
	if files, err := os.ReadDir(c.ExtractDirectory); err != nil || len(files) != 0 {
		t.Fatalf("extractor files leaked: %v %v", files, err)
	}
	output := extractionOutput{limit: 3, cancel: cancel}
	if _, err = output.Write([]byte("four")); err == nil || !output.overflow || output.Len() != 0 {
		t.Fatal("unbounded extractor output")
	}
}

// Uses the release's real standalone tool, but only a stalled loopback HTTP
// server. No platform requests or TeamSpeak connections are involved.
func TestStandaloneExtractorCancellation(t *testing.T) {
	tool := os.Getenv("TSAIO_TEST_YTDLP")
	if tool == "" {
		t.Skip("explicit standalone yt-dlp path required")
	}
	directory := t.TempDir()
	outer := t.TempDir()
	for _, name := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(name, outer)
	}
	requested := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	c := NewCatalog()
	c.YTDLP, c.Proxy, c.ExtractDirectory = tool, "direct", directory
	for n := 0; n < 3; n++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		result := make(chan error, 1)
		go func() {
			_, err := c.extract(ctx, server.URL+"/track", "--force-generic-extractor", "--dump-single-json")
			result <- err
		}()
		select {
		case <-requested:
		case err := <-result:
			cancel()
			t.Fatalf("extractor exited before request: %v", err)
		case <-ctx.Done():
			cancel()
			t.Fatal("standalone extractor did not reach local server")
		}
		var unpacked int64
		err := filepath.WalkDir(directory, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				info, err := d.Info()
				if err != nil {
					return err
				}
				unpacked += info.Size()
			}
			return nil
		})
		start := time.Now()
		cancel()
		if resultErr := <-result; !errors.Is(resultErr, context.Canceled) {
			t.Fatalf("expected cancellation: %v", resultErr)
		}
		if err != nil || unpacked == 0 {
			t.Fatalf("standalone unpacking not observed: bytes=%d err=%v", unpacked, err)
		}
		for _, path := range []string{directory, outer} {
			if files, err := os.ReadDir(path); err != nil || len(files) != 0 {
				t.Fatalf("temporary files leaked: %v %v", files, err)
			}
		}
		if len(c.extractGate) != 0 {
			t.Fatal("extractor slot leaked")
		}
		t.Logf("cycle=%d unpacked_bytes=%d cleanup_ms=%d remaining_files=0", n+1, unpacked, time.Since(start).Milliseconds())
	}
}

func TestExtractorCrashCleanup(t *testing.T) {
	directory := t.TempDir()
	// Startup removes only owned crash leftovers and preserves unrelated files.
	stale := filepath.Join(directory, "extract-crashed", "_MEIstale")
	if err := os.MkdirAll(stale, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "library"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(directory, "keep")
	if err := os.WriteFile(keep, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := NewMedia(directory, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("crash files retained: %v", err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "untouched" {
		t.Fatal("unrelated file changed", err)
	}
}

func TestLiveForeignCatalog(t *testing.T) {
	raw := os.Getenv("TSAIO_TEST_FOREIGN_URL")
	if raw == "" {
		t.Skip("explicit platform URL required")
	}
	ref, err := Identify(raw, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	c := NewCatalog()
	c.YTDLP = os.Getenv("TSAIO_TEST_YTDLP")
	result, err := c.Read(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete || result.Total != len(result.Tracks) || result.Total == 0 {
		t.Fatal("incomplete result")
	}
	t.Logf("provider=%s kind=%s title=%q total=%d first=%q", ref.Provider, ref.Kind, result.Title, result.Total, result.Tracks[0].Title)
	if query := os.Getenv("TSAIO_TEST_FOREIGN_QUERY"); query != "" {
		rows, err := c.Search(ctx, ref.Provider, query, 1)
		if err != nil || len(rows) == 0 {
			t.Fatalf("search %d %v", len(rows), err)
		}
		t.Logf("search rows=%d first=%q", len(rows), rows[0].Title)
	}
}
