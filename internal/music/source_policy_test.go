package music

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/AynaLivePlayer/miaosic"
)

type orderedProvider struct {
	miaosic.MediaProvider
	name, id, source string
	calls            *[]string
	searchErr        error
	audioErr         error
	empty            bool
}

func (p *orderedProvider) SetContext(context.Context) {}
func (p *orderedProvider) Search(string, int, int) ([]miaosic.MediaInfo, error) {
	*p.calls = append(*p.calls, "search:"+p.name)
	if p.searchErr != nil || p.empty {
		return nil, p.searchErr
	}
	return []miaosic.MediaInfo{{Meta: miaosic.NewMetaData(p.name, p.id), Title: "Test Song", Artists: []string{"Test Artist"}, DurationMS: 5000}}, nil
}
func (p *orderedProvider) GetMediaUrl(miaosic.MetaData, miaosic.Quality) ([]miaosic.MediaUrl, error) {
	*p.calls = append(*p.calls, "audio:"+p.name)
	if p.audioErr != nil {
		return nil, p.audioErr
	}
	return []miaosic.MediaUrl{{Url: p.source}}, nil
}

func orderedCatalog(calls *[]string) (*Catalog, map[string]*orderedProvider) {
	ps := map[string]*orderedProvider{
		"kuwo":  {name: "kuwo", id: "123", source: "https://example.com/kuwo", calls: calls},
		"qq":    {name: "qq", id: "003joRpF3wA7e8", source: "https://example.com/qq", calls: calls},
		"kugou": {name: "kugou", id: "12a5e03aa5d8b3924d6e5fff7682aa3a", source: "https://example.com/kugou", calls: calls},
	}
	c := &Catalog{domestic: map[string]*domesticProvider{}}
	for name, p := range ps {
		c.domestic[name] = &domesticProvider{api: p, gate: make(chan struct{}, 1)}
	}
	return c, ps
}

func TestAutomaticSearchOrder(t *testing.T) {
	calls := []string{}
	c, ps := orderedCatalog(&calls)
	ps["kugou"].searchErr = errors.New("unavailable")
	ps["qq"].empty = true
	policy := SourcePolicy{SearchOrder: []string{"kugou", "qq", "kuwo"}, SpotifyOrder: []string{"qq"}}
	if err := c.SetSourcePolicy(policy); err != nil {
		t.Fatal(err)
	}
	tracks, err := c.Search(context.Background(), "auto", "Test Song", 1)
	if err != nil || len(tracks) != 1 || tracks[0].Reference.Provider != "kuwo" || !reflect.DeepEqual(calls, []string{"search:kugou", "search:qq", "search:kuwo"}) {
		t.Fatalf("automatic search: %+v %v calls=%v", tracks, err, calls)
	}
	// A changed policy applies to the next lookup without restarting the catalog.
	policy.SearchOrder = []string{"qq", "kuwo"}
	if err = c.SetSourcePolicy(policy); err != nil {
		t.Fatal(err)
	}
	policy.SearchOrder[0] = "kugou"
	copy := c.SourcePolicy()
	copy.SearchOrder[0] = "kugou"
	ps["qq"].empty = false
	calls = nil
	tracks, err = c.Search(context.Background(), "auto", "Test Song", 1)
	if err != nil || len(tracks) != 1 || tracks[0].Reference.Provider != "qq" || !reflect.DeepEqual(calls, []string{"search:qq"}) {
		t.Fatalf("policy update or ownership: %+v %v calls=%v", tracks, err, calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = c.Search(ctx, "auto", "Test Song", 1); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled lookup continued", err)
	}
}

func TestSourcePolicyRejectsRecursiveAndRetiredSources(t *testing.T) {
	for _, policy := range []SourcePolicy{
		{}, {SearchOrder: []string{"qq", "qq"}, SpotifyOrder: []string{"qq"}},
		{SearchOrder: []string{"spotify"}, SpotifyOrder: []string{"qq"}},
		{SearchOrder: []string{"netease"}, SpotifyOrder: []string{"qq"}},
		{SearchOrder: []string{"qq"}, SpotifyOrder: []string{"auto"}},
	} {
		if err := policy.Validate(); err == nil {
			t.Fatal("invalid source policy accepted", policy)
		}
	}
	if err := (SourcePolicy{SearchOrder: []string{"qq"}, SpotifyOrder: []string{}}).Validate(); err == nil {
		t.Fatal("Spotify cannot play without a fallback source")
	}
}

func TestNativeAndSpotifyFallbackOrders(t *testing.T) {
	calls := []string{}
	c, ps := orderedCatalog(&calls)
	ps["qq"].audioErr = errors.New("no full audio")
	policy := SourcePolicy{SearchOrder: []string{"kugou", "kuwo", "qq"}, SpotifyOrder: []string{"kuwo", "kugou"}}
	if err := c.SetSourcePolicy(policy); err != nil {
		t.Fatal(err)
	}
	original := Track{Reference: Reference{Provider: "qq", Kind: "track", ID: ps["qq"].id}, Title: "Test Song", Artists: []string{"Test Artist"}, DurationMS: 5000}
	check := func(want string) {
		t.Helper()
		for sources, err := range c.audioBatches(context.Background(), original.Reference, original) {
			if err == nil && len(sources) > 0 {
				if sources[0].Track == nil || sources[0].Track.Reference.Provider != want {
					t.Fatal("wrong fallback attribution", sources[0].Track)
				}
				return
			}
		}
		t.Fatal("no fallback found")
	}
	check("kugou")
	if !reflect.DeepEqual(calls, []string{"audio:qq", "search:kugou", "audio:kugou"}) {
		t.Fatal("ordinary fallback ignored order or eagerly queried later sources", calls)
	}
	original.Reference = Reference{Provider: "spotify", Kind: "track", ID: "0VjIjW4GlUZAMYd2vXMi3b"}
	calls = nil
	check("kuwo")
	if !reflect.DeepEqual(calls, []string{"search:kuwo", "audio:kuwo"}) {
		t.Fatal("Spotify did not use its separate order", calls)
	}
}
