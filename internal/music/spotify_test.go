package music

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type testRoundTripper func(*http.Request) (*http.Response, error)

func (f testRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestSpotifyPaginationAndMatching(t *testing.T) {
	c := NewCatalog()
	c.spotify.token = "test-anonymous"
	c.spotify.expires = time.Now().Add(time.Hour)
	c.spotify.hashes = map[string]string{"queryPlaylist": "test"}
	defer c.spotify.client.CloseIdleConnections()
	pages := 0
	partial := false
	other := false
	changed := false
	c.spotify.client.Transport = testRoundTripper(func(r *http.Request) (*http.Response, error) {
		var body struct {
			Variables struct {
				Offset int `json:"offset"`
			} `json:"variables"`
		}
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Fatal(e)
		}
		if r.URL.Host != "api-partner.spotify.com" || r.Header.Get("Authorization") != "Bearer test-anonymous" {
			t.Fatal("wrong destination or session")
		}
		pages++
		offset := body.Variables.Offset
		if offset != 0 && offset != 1 {
			t.Fatal("bad offset", offset)
		}
		id := "0VjIjW4GlUZAMYd2vXMi3b"
		if offset == 1 {
			id = "4uLU6hMCjMI75M1A2tKUQC"
		}
		kind := "Track"
		if other {
			kind = "Episode"
		}
		item := map[string]any{"itemV2": map[string]any{"data": map[string]any{"__typename": kind, "uri": "spotify:track:" + id, "id": id, "name": "Title", "duration": map[string]any{"totalMilliseconds": 200000}, "artists": map[string]any{"items": []any{map[string]any{"profile": map[string]any{"name": "Singer"}}}}}}}
		items := []any{item}
		var next any = 1
		if offset == 1 {
			next = nil
			if partial {
				items = []any{}
			}
		}
		total := 2
		if offset == 1 && changed {
			total = 3
		}
		data, _ := json.Marshal(map[string]any{"data": map[string]any{"playlistV2": map[string]any{"id": "37i9dQZF1DXcBWIGoYBM5M", "name": "Test playlist", "content": map[string]any{"totalCount": total, "pagingInfo": map[string]any{"nextOffset": next}, "items": items}}}})
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})
	ref := Reference{Provider: "spotify", Kind: "playlist", ID: "37i9dQZF1DXcBWIGoYBM5M"}
	list, e := c.Read(context.Background(), ref)
	if e != nil || !list.Complete || list.Total != 2 || pages != 2 || list.Tracks[0].Reference.ID == list.Tracks[1].Reference.ID {
		t.Fatalf("%+v %v pages=%d", list, e, pages)
	}
	partial = true
	if _, e = c.Read(context.Background(), ref); e == nil {
		t.Fatal("accepted missing page")
	}
	partial = false
	changed = true
	if _, e = c.Read(context.Background(), ref); e == nil {
		t.Fatal("accepted changed total")
	}
	changed = false
	other = true
	if _, e = c.Read(context.Background(), ref); e == nil {
		t.Fatal("silently accepted unsupported item")
	}
	original := Track{Title: "Blinding Lights", Artists: []string{"The Weeknd"}, DurationMS: 200040}
	candidate := Track{Title: "The Weeknd - Blinding Lights (Official Audio)", DurationMS: 201000}
	if matchingScore(original, candidate) < 0 {
		t.Fatal("rejected matching song")
	}
	for _, bad := range []Track{{Title: "Another singer - Blinding Lights", DurationMS: 200000}, {Title: "The Weeknd - Blinding Lights (Live)", DurationMS: 200000}, {Title: "The Weeknd - Blinding Lights", DurationMS: 30000}, {Title: "The Weeknd - Blinding Lights (cover)", DurationMS: 200000}, {Title: "The Weeknd - Blinding Lights", DurationMS: 0}} {
		if matchingScore(original, bad) >= 0 {
			t.Fatal("accepted wrong version", bad)
		}
	}
	// Fixed clock, public client secret transform, RFC-compatible HMAC truncation.
	if got := spotifyOTP([]byte{1, 2, 3}, time.Unix(59, 0)); got != "426351" {
		t.Fatalf("otp=%s", got)
	}
}
