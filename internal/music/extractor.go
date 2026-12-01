package music

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"ts-aio/internal/toolpath"
)

var ErrExtractorUnavailable = errors.New("未找到 yt-dlp 解析工具，请将便携工具放在程序旁的 tools 目录，或配置 music_tools.yt_dlp")

// SourceError contains only messages authored by TS-AIO, never upstream diagnostics.
type SourceError string

func (e SourceError) Error() string { return string(e) }

// The same explicit proxy is used for extraction and CDN download; signed media URLs may bind to the exit IP.
func (c *Catalog) extractorProxy() (*url.URL, error) {
	proxy := c.ProxySetting()
	if proxy == "direct" {
		return nil, nil
	}
	if proxy != "" {
		u, e := url.Parse(proxy)
		if e != nil || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			return nil, SourceError("music_tools.proxy 必须是 HTTP(S)/SOCKS5 代理地址或 direct")
		}
		port, portErr := strconv.Atoi(u.Port())
		if _, _, err := net.SplitHostPort(u.Host); err != nil || portErr != nil || port < 1 || port > 65535 {
			return nil, SourceError("代理地址须包含有效主机和端口")
		}
		return u, nil
	}
	return http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: "https", Host: "www.youtube.com"}})
}
func extractedProvider(provider string) bool {
	return provider == "youtube" || provider == "youtube_music" || provider == "soundcloud" || provider == "bandcamp"
}
func referenceURL(ref Reference) string {
	switch ref.Provider {
	case "youtube", "youtube_music":
		host := "www.youtube.com"
		if ref.Provider == "youtube_music" {
			host = "music.youtube.com"
		}
		if ref.Kind == "playlist" {
			return "https://" + host + "/playlist?list=" + url.QueryEscape(ref.ID)
		}
		return "https://" + host + "/watch?v=" + url.QueryEscape(ref.ID)
	case "bandcamp":
		return "https://" + ref.ID
	case "bilibili":
		bv, p := biliParts(ref.ID)
		return "https://www.bilibili.com/video/" + bv + "?p=" + strconv.Itoa(p)
	case "soundcloud":
		return (&url.URL{Scheme: "https", Host: "soundcloud.com", Path: "/" + ref.ID}).String()
	}
	return ""
}

type extractedInfo struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Artists    []string `json:"artists"`
	Artist     string   `json:"artist"`
	Uploader   string   `json:"uploader"`
	Album      string   `json:"album"`
	Thumbnail  string   `json:"thumbnail"`
	Thumbnails []struct {
		URL string `json:"url"`
	} `json:"thumbnails"`
	Duration      float64           `json:"duration"`
	WebpageURL    string            `json:"webpage_url"`
	URL           string            `json:"url"`
	Protocol      string            `json:"protocol"`
	FormatID      string            `json:"format_id"`
	ACodec        string            `json:"acodec"`
	VCodec        string            `json:"vcodec"`
	Availability  string            `json:"availability"`
	LiveStatus    string            `json:"live_status"`
	Headers       map[string]string `json:"http_headers"`
	Entries       []*extractedInfo  `json:"entries"`
	PlaylistCount *int              `json:"playlist_count"`
}

// Cancel immediately on output overflow; neither metadata nor diagnostics may grow forever.
type extractionOutput struct {
	bytes.Buffer
	limit    int
	cancel   context.CancelFunc
	overflow bool
}

func (b *extractionOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		b.overflow = true
		b.cancel()
		return 0, SourceError("解析结果超过大小限制")
	}
	return b.Buffer.Write(p)
}
func (c *Catalog) extract(ctx context.Context, input string, options ...string) (info extractedInfo, err error) {
	select {
	case c.extractGate <- struct{}{}:
		defer func() { <-c.extractGate }()
	case <-ctx.Done():
		return info, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	path := c.YTDLP
	if path == "" {
		path = toolpath.Find("yt-dlp")
	}
	if path == "" {
		return info, ErrExtractorUnavailable
	}
	proxy, e := c.requestProxy(ctx)
	if e != nil {
		return info, e
	}
	proxyURL := ""
	if proxy != nil {
		proxyURL = proxy.String()
	}
	args := []string{"--proxy", proxyURL, "--abort-on-error", "--ignore-config", "--no-plugin-dirs", "--no-cache-dir", "--no-warnings", "--no-progress", "--no-colors", "--socket-timeout", "10", "--retries", "0", "--extractor-retries", "0", "--skip-download", "--no-js-runtimes"}
	js := c.JSRuntime
	if js == "" {
		// Portable releases include Node; prefer it over an unrelated host runtime.
		for _, name := range []string{"node", "deno", "qjs"} {
			if p := toolpath.Find(name); p != "" {
				kind := name
				if kind == "qjs" {
					kind = "quickjs"
				}
				js = kind + ":" + p
				break
			}
		}
	}
	if js != "" {
		args = append(args, "--js-runtimes", js)
	}
	args = append(args, options...)
	args = append(args, "--", input)
	cmd := exec.CommandContext(ctx, path, args...)
	// Standalone yt-dlp unpacks Python into temporary files. Killing its process
	// tree also kills the bootloader's cleanup, so own that directory ourselves.
	directory, e := os.MkdirTemp(c.ExtractDirectory, "extract-")
	if e != nil {
		return info, SourceError("无法创建音乐解析临时目录")
	}
	defer func() {
		if e := os.RemoveAll(directory); e != nil {
			err = SourceError("音乐解析临时目录清理失败，请检查缓存目录权限")
		}
	}()
	cmd.Env = append(os.Environ(), "TMPDIR="+directory, "TMP="+directory, "TEMP="+directory)
	extractorProcess(cmd)
	output := extractionOutput{limit: 32 << 20, cancel: cancel}
	diagnostic := extractionOutput{limit: 32 << 10, cancel: cancel}
	cmd.Stdout, cmd.Stderr = &output, &diagnostic
	if e := cmd.Run(); e != nil {
		if output.overflow || diagnostic.overflow {
			return info, SourceError("平台解析结果过大，已停止解析")
		}
		if ctx.Err() != nil {
			return info, ctx.Err()
		}
		// Do not send signed URLs, cookies, or local paths from tool diagnostics to users/logs.
		detail := strings.ToLower(diagnostic.String())
		switch {
		case strings.Contains(detail, "drm"):
			return info, SourceError("该歌曲受平台内容保护，未提供可播放的完整音源")
		case strings.Contains(detail, "sign in") || strings.Contains(detail, "login") || strings.Contains(detail, "cookies"):
			return info, SourceError("平台要求登录或验证后才能读取此内容")
		case strings.Contains(detail, "requested format"):
			return info, SourceError("该歌曲暂无可下载的完整直连音频")
		default:
			return info, SourceError("平台解析失败，内容可能不可用或网络受限，请稍后重试")
		}
	}
	if err = json.Unmarshal(output.Bytes(), &info); err != nil {
		return info, SourceError("平台返回了无效的音乐信息")
	}
	return info, nil
}

func (i *extractedInfo) track(provider string) (Track, error) {
	if i == nil || strings.TrimSpace(i.Title) == "" {
		return Track{}, SourceError("歌单中存在无法读取的歌曲")
	}
	ref := Reference{Provider: provider, Kind: "track", ID: i.ID}
	if provider == "soundcloud" || provider == "bandcamp" {
		raw := i.WebpageURL
		if raw == "" {
			raw = i.URL
		}
		var err error
		ref, err = Identify(raw, provider, "track")
		if err != nil {
			return Track{}, err
		}
	}
	var err error
	ref, err = validateReference(ref, provider, "track")
	if err != nil {
		return Track{}, err
	}
	ref.URL = referenceURL(ref)
	artists := i.Artists
	if len(artists) == 0 {
		if i.Artist != "" {
			artists = []string{i.Artist}
		} else if i.Uploader != "" {
			artists = []string{i.Uploader}
		}
	}
	cover := i.Thumbnail
	if cover == "" && len(i.Thumbnails) > 0 {
		cover = i.Thumbnails[len(i.Thumbnails)-1].URL
	}
	if !httpURL(cover) {
		cover = ""
	}
	return Track{Reference: ref, Title: i.Title, Artists: artists, Album: i.Album, Cover: cover, DurationMS: int64(i.Duration * 1000)}, nil
}
func (c *Catalog) readExtracted(ctx context.Context, ref Reference) (Collection, error) {
	args := []string{"--dump-single-json", "--ignore-no-formats-error"}
	if ref.Provider == "soundcloud" {
		args = append(args, "--extractor-args", "soundcloud:formats=none")
	}
	if ref.Kind == "playlist" {
		args = append(args, "--playlist-items", "1:10001")
		if ref.Provider != "soundcloud" && ref.Provider != "bandcamp" {
			args = append(args, "--flat-playlist")
		}
	} else {
		args = append(args, "--no-playlist")
	}
	info, err := c.extract(ctx, referenceURL(ref), args...)
	if err != nil {
		return Collection{}, err
	}
	collection := Collection{Reference: ref, Title: info.Title, Tracks: []Track{}}
	if ref.Kind == "track" {
		info.Entries = []*extractedInfo{&info}
	} else if len(info.Entries) > 10000 || info.PlaylistCount != nil && *info.PlaylistCount != len(info.Entries) {
		return collection, SourceError("平台未返回完整歌单，或歌单超过 10000 首")
	}
	for _, entry := range info.Entries {
		track, err := entry.track(ref.Provider)
		if err != nil {
			return collection, err
		}
		collection.Tracks = append(collection.Tracks, track)
	}
	collection.Total = len(collection.Tracks)
	collection.Complete = true
	return collection, nil
}
func (c *Catalog) searchExtracted(ctx context.Context, provider, query string, page int) ([]Track, error) {
	if provider == "bandcamp" {
		return nil, SourceError("Bandcamp 请使用歌曲或专辑完整链接")
	}
	prefix := "ytsearch"
	if provider == "soundcloud" {
		prefix = "scsearch"
	}
	args := []string{"--playlist-items", fmt.Sprintf("%d:%d", (page-1)*20+1, page*20), "--dump-single-json", "--ignore-no-formats-error"}
	args = append(args, "--flat-playlist")
	info, err := c.extract(ctx, fmt.Sprintf("%s%d:%s", prefix, page*20, query), args...)
	if err != nil {
		return nil, err
	}
	tracks := []Track{}
	for _, entry := range info.Entries {
		track, err := entry.track(provider)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, track)
	}
	return tracks, nil
}
func (c *Catalog) audioExtracted(ctx context.Context, ref Reference) ([]AudioSource, error) {
	proxy, err := c.requestProxy(ctx)
	if err != nil {
		return nil, err
	}
	pinned := &musicProxy{url: proxy}
	ctx = context.WithValue(ctx, musicProxyKey{}, pinned)
	info, err := c.extract(ctx, referenceURL(ref), "--no-playlist", "-f", "bestaudio[protocol=https][format_id!*=preview]/bestaudio[protocol=http][format_id!*=preview]", "--print", "%(.{id,url,protocol,format_id,acodec,vcodec,http_headers,live_status})j")
	if err != nil {
		return nil, err
	}
	if info.LiveStatus == "is_live" || info.LiveStatus == "is_upcoming" || info.LiveStatus == "post_live" {
		return nil, SourceError("点歌台暂不接受直播，请选择已发布的完整歌曲")
	}
	if !httpURL(info.URL) || (info.Protocol != "https" && info.Protocol != "http") || strings.Contains(info.FormatID, "preview") || info.VCodec != "none" {
		return nil, SourceError("平台未返回完整的直连音频")
	}
	return []AudioSource{{URL: info.URL, Headers: info.Headers, Provider: ref.Provider, Quality: info.ACodec, proxy: pinned}}, nil
}

func (c *Catalog) ProxySetting() string {
	if p := c.runtimeProxy.Load(); p != nil {
		return *p
	}
	return c.Proxy
}
func (c *Catalog) SetProxy(value string) error {
	if err := ValidateProxy(value); err != nil {
		return err
	}
	c.runtimeProxy.Store(&value)
	c.spotify.client.CloseIdleConnections()
	return nil
}

type musicProxyKey struct{}
type musicProxy struct{ url *url.URL }

func (c *Catalog) requestProxy(ctx context.Context) (*url.URL, error) {
	if pinned, ok := ctx.Value(musicProxyKey{}).(*musicProxy); ok {
		return pinned.url, nil
	}
	return c.extractorProxy()
}
func ValidateProxy(value string) error {
	_, err := (&Catalog{Proxy: value}).extractorProxy()
	return err
}
