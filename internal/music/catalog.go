package music

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/AynaLivePlayer/miaosic"
	"github.com/AynaLivePlayer/miaosic/providers/kugou"
	"github.com/AynaLivePlayer/miaosic/providers/kuwo"
	"github.com/AynaLivePlayer/miaosic/providers/qq"
)

type Track struct {
	Reference  Reference `json:"reference"`
	Title      string    `json:"title"`
	Artists    []string  `json:"artists"`
	Album      string    `json:"album"`
	Cover      string    `json:"cover"`
	DurationMS int64     `json:"duration_ms"`
}
type Collection struct {
	Reference Reference `json:"reference"`
	Title     string    `json:"title"`
	Tracks    []Track   `json:"tracks"`
	Total     int       `json:"total"`
	Complete  bool      `json:"complete"`
}
type AudioSource struct {
	proxy    *musicProxy
	domestic *domesticRoute
	Track    *Track
	URL      string
	Headers  map[string]string
	Provider string
	Quality  string
}
type domesticAPI interface {
	miaosic.MediaProvider
	SetContext(context.Context)
}
type domesticProvider struct {
	api  domesticAPI
	gate chan struct{}
}
type Catalog struct {
	DomesticProxy           func(context.Context) (string, error)
	domesticNetwork         domesticRouteState
	runtimeProxy            atomic.Pointer[string]
	runtimeSourcePolicy     atomic.Pointer[SourcePolicy]
	domestic                map[string]*domesticProvider
	YTDLP, JSRuntime, Proxy string
	ExtractDirectory        string
	extractGate             chan struct{}
	spotify                 spotifySession
	bili                    biliSession
}

func NewCatalog() *Catalog {
	c := &Catalog{domestic: map[string]*domesticProvider{}, extractGate: make(chan struct{}, 1)}
	for _, p := range []domesticAPI{qq.NewQQMusicProvider("qq"), kuwo.NewKuwo(), kugou.NewKugou(false)} {
		if routed, ok := p.(interface{ SetTransport(http.RoundTripper) }); ok {
			routed.SetTransport(catalogDomesticTransport{catalog: c})
		}
		if routed, ok := p.(interface {
			SetDialContext(func(context.Context, string, string) (net.Conn, error))
		}); ok {
			routed.SetDialContext(c.domesticDial)
		}
		c.domestic[p.GetName()] = &domesticProvider{api: p, gate: make(chan struct{}, 1)}
	}
	c.initSpotify()
	return c
}
func (c *Catalog) use(ctx context.Context, provider string, fn func(domesticAPI) error) error {
	p := c.domestic[provider]
	if p == nil {
		return fmt.Errorf("%s 音源适配器尚未连接", providers[provider])
	}
	// Provider libraries keep mutable device/session state. Serialize per platform,
	// not per station; playback from cached media does not hold this gate.
	select {
	case p.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { p.api.SetContext(context.Background()); <-p.gate }()
	p.api.SetContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(p.api)
}
func fromMedia(m miaosic.MediaInfo) Track {
	artists := m.Artists
	if len(artists) == 0 && m.Artist != "" {
		artists = []string{m.Artist}
	}
	cover := m.Cover.Url
	if !httpURL(cover) {
		cover = ""
	}
	return Track{Reference: Reference{Provider: m.Meta.Provider, Kind: "track", ID: m.Meta.Identifier}, Title: m.Title, Artists: artists, Album: m.Album, Cover: cover, DurationMS: m.DurationMS}
}
func httpURL(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil
}
func (c *Catalog) Search(ctx context.Context, provider, query string, page int) (tracks []Track, err error) {
	query = strings.TrimSpace(query)
	if query == "" || len(query) > 500 || page < 1 || page > 100 {
		return nil, errors.New("搜索词不能为空，页码应为 1–100")
	}
	if provider == "auto" {
		return c.searchAutomatic(ctx, query, page)
	}
	if provider == "bilibili" {
		return nil, SourceError("B站请使用 BV 号或视频/公开合集链接")
	}
	if provider == "spotify" {
		return c.searchSpotify(ctx, query, page)
	}
	if extractedProvider(provider) {
		return c.searchExtracted(ctx, provider, query, page)
	}
	tracks = []Track{}
	ctx, _, err = c.pinDomesticRoute(ctx)
	if err != nil {
		return nil, err
	}
	err = c.use(ctx, provider, func(p domesticAPI) error {
		rows, e := p.Search(query, page, 20)
		if e != nil {
			return e
		}
		for _, row := range rows {
			if row.Meta.Identifier != "" {
				tracks = append(tracks, fromMedia(row))
			}
		}
		return nil
	})
	return
}
func (c *Catalog) Read(ctx context.Context, ref Reference) (collection Collection, err error) {
	ref, err = validateReference(ref, "", "")
	if err != nil {
		return
	}
	if ref.Provider == "bilibili" {
		return c.readBilibili(ctx, ref)
	}
	if ref.Provider == "radio" {
		station, e := c.RadioStation(ctx, ref.ID)
		if e != nil {
			return collection, e
		}
		t := station.Track()
		return Collection{Reference: ref, Title: t.Title, Tracks: []Track{t}, Total: 1, Complete: true}, nil
	}
	if ref.Provider == "spotify" {
		return c.readSpotify(ctx, ref)
	}
	if extractedProvider(ref.Provider) {
		return c.readExtracted(ctx, ref)
	}
	collection = Collection{Reference: ref, Tracks: []Track{}}
	ctx, _, err = c.pinDomesticRoute(ctx)
	if err != nil {
		return collection, err
	}
	err = c.use(ctx, ref.Provider, func(p domesticAPI) error {
		meta := miaosic.NewMetaData(ref.Provider, ref.ID)
		if ref.Kind == "track" {
			m, e := p.GetMediaInfo(meta)
			if e != nil {
				return e
			}
			collection.Title = m.Title
			collection.Tracks = []Track{fromMedia(m)}
			collection.Total = 1
			collection.Complete = true
			return nil
		}
		playlist, e := p.GetPlaylist(meta)
		if e != nil {
			return e
		}
		if playlist == nil || !playlist.Complete || len(playlist.Medias) != playlist.Total {
			return errors.New("平台未返回完整歌单，请稍后重试")
		}
		collection.Title = playlist.Title
		collection.Total = playlist.Total
		collection.Complete = true
		for _, m := range playlist.Medias {
			collection.Tracks = append(collection.Tracks, fromMedia(m))
		}
		return nil
	})
	return
}
func (c *Catalog) Audio(ctx context.Context, ref Reference) (sources []AudioSource, err error) {
	ref, err = validateReference(ref, "", "track")
	if err != nil {
		return
	}
	if ref.Provider == "bilibili" {
		return c.audioBilibili(ctx, ref)
	}
	if ref.Provider == "spotify" {
		return c.audioSpotify(ctx, ref)
	}
	if extractedProvider(ref.Provider) {
		return c.audioExtracted(ctx, ref)
	}
	ctx, route, err := c.pinDomesticRoute(ctx)
	if err != nil {
		return nil, err
	}
	err = c.use(ctx, ref.Provider, func(p domesticAPI) error {
		rows, e := p.GetMediaUrl(miaosic.NewMetaData(ref.Provider, ref.ID), miaosic.Quality320k)
		if e != nil {
			return e
		}
		for _, row := range rows {
			if httpURL(row.Url) {
				sources = append(sources, AudioSource{URL: row.Url, Headers: row.Header, Provider: ref.Provider, Quality: string(row.Quality), domestic: route})
			}
		}
		if len(sources) == 0 {
			return SourceError("该平台未返回匿名完整音源，可能涉及登录、会员或版权限制；可请管理员在音源账号中扫码登录对应平台")
		}
		return nil
	})
	return
}
