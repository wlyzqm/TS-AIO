package music

import (
	"context"
	"iter"
)

// Resume only after the caller has rejected the previous URL/file. This keeps
// successful playback from invoking lower-priority sources or an extractor.
func (c *Catalog) audioBatches(ctx context.Context, ref Reference, originals ...Track) iter.Seq2[[]AudioSource, error] {
	return func(yield func([]AudioSource, error) bool) {
		policy := c.SourcePolicy()
		order := policy.SearchOrder
		if ref.Provider == "spotify" {
			order = policy.SpotifyOrder
		} else {
			if !yield(c.Audio(ctx, ref)) {
				return
			}
			if !fallbackProvider(ref.Provider) {
				return
			}
		}
		var original Track
		if len(originals) > 0 && sameSource(originals[0].Reference, ref) && originals[0].Title != "" && len(originals[0].Artists) > 0 && originals[0].DurationMS > 0 {
			original = originals[0]
		} else {
			reportPreparation(ctx, "正在读取歌曲元数据以寻找匹配音源")
			collection, err := c.Read(ctx, ref)
			if err != nil {
				yield(nil, err)
				return
			}
			if len(collection.Tracks) != 1 {
				yield(nil, SourceError("无法确定要匹配的歌曲"))
				return
			}
			original = collection.Tracks[0]
		}
		for _, provider := range order {
			if provider == ref.Provider {
				continue
			}
			if ctx.Err() != nil {
				yield(nil, ctx.Err())
				return
			}
			reportPreparation(ctx, "正在按音源顺序匹配歌名、作者与时长 · "+providers[provider])
			lookup, cancel := context.WithTimeout(ctx, sourceLookupTimeout(provider))
			sources, err := c.matchTrack(lookup, original, provider)
			cancel()
			if !yield(sources, err) {
				return
			}
		}
	}
}

func fallbackProvider(provider string) bool {
	switch provider {
	case "kuwo", "qq", "kugou", "youtube", "youtube_music", "soundcloud":
		return true
	}
	return false
}
