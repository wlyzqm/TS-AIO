package music

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SourcePolicy separates ordinary requests from Spotify's metadata-only source.
// Spotify cannot be a fallback target because it has no native audio resolver.
type SourcePolicy struct {
	SearchOrder  []string `json:"search_order"`
	SpotifyOrder []string `json:"spotify_order"`
}

func DefaultSourcePolicy() SourcePolicy {
	return SourcePolicy{
		SearchOrder:  []string{"kuwo", "qq", "kugou", "youtube"},
		SpotifyOrder: []string{"kuwo", "qq", "kugou", "youtube"},
	}
}

func (s SourcePolicy) Validate() error {
	if len(s.SearchOrder) == 0 {
		return errors.New("自动搜索至少启用一个音源")
	}
	if len(s.SpotifyOrder) == 0 {
		return errors.New("Spotify 播放依赖后备音源，至少保留一个匹配音源")
	}
	for _, list := range [][]string{s.SearchOrder, s.SpotifyOrder} {
		seen := map[string]bool{}
		for _, provider := range list {
			switch provider {
			case "kuwo", "qq", "kugou", "youtube", "youtube_music", "soundcloud":
			default:
				return fmt.Errorf("不支持的回退音源：%s", provider)
			}
			if seen[provider] {
				return errors.New("回退顺序不能包含重复音源")
			}
			seen[provider] = true
		}
	}
	return nil
}

func (s SourcePolicy) clone() SourcePolicy {
	return SourcePolicy{SearchOrder: append([]string{}, s.SearchOrder...), SpotifyOrder: append([]string{}, s.SpotifyOrder...)}
}

func (c *Catalog) SourcePolicy() SourcePolicy {
	if s := c.runtimeSourcePolicy.Load(); s != nil {
		return s.clone()
	}
	return DefaultSourcePolicy()
}

func (c *Catalog) SetSourcePolicy(s SourcePolicy) error {
	if err := s.Validate(); err != nil {
		return err
	}
	s = s.clone()
	c.runtimeSourcePolicy.Store(&s)
	return nil
}

func sourceLookupTimeout(provider string) time.Duration {
	if extractedProvider(provider) {
		return 90 * time.Second
	}
	return 6 * time.Second
}

func (c *Catalog) searchAutomatic(ctx context.Context, query string, page int) ([]Track, error) {
	failed := []string{}
	for _, provider := range c.SourcePolicy().SearchOrder {
		lookup, cancel := context.WithTimeout(ctx, sourceLookupTimeout(provider))
		tracks, err := c.Search(lookup, provider, query, page)
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil && len(tracks) > 0 {
			return tracks, nil
		}
		if err != nil {
			failed = append(failed, providers[provider])
		}
	}
	if len(failed) > 0 {
		return nil, SourceError("未找到可用搜索结果，部分音源暂时不可用：" + strings.Join(failed, "、"))
	}
	return []Track{}, nil
}
