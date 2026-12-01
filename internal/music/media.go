package music

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ts-aio/internal/audio"
)

// Media owns only temporary files, not a growing in-memory or disk library.
type Media struct {
	prepareMu      sync.Mutex
	foreground     int
	prefetchCancel context.CancelFunc
	background     chan struct{}
	covers         chan struct{}
	playing        chan struct{}
	Catalog        func() *Catalog
	Directory      string
	FFmpeg         string
	prepare        chan struct{}
	client         *http.Client
	foreignClient  *http.Client
}

func NewMedia(directory, ffmpeg string, catalog func() *Catalog) (*Media, error) {
	if e := os.MkdirAll(directory, 0700); e != nil {
		return nil, e
	}
	// A data directory belongs to one TS-AIO process. Remove files left by a crash.
	entries, e := os.ReadDir(directory)
	if e != nil {
		return nil, e
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "extract-") {
			if e = os.RemoveAll(filepath.Join(directory, entry.Name())); e != nil {
				return nil, e
			}
		}
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "track-") {
			if e = os.Remove(filepath.Join(directory, entry.Name())); e != nil {
				return nil, e
			}
		}
	}
	transport := &http.Transport{MaxIdleConns: 4, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second, DialContext: publicAudioDial}
	client := &http.Client{Transport: transport, Timeout: 3 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("音源重定向次数过多")
		}
		if r.URL.Scheme != "https" && r.URL.Scheme != "http" {
			return errors.New("音源协议无效")
		}
		return nil
	}}
	foreignTransport := &http.Transport{MaxIdleConns: 2, MaxIdleConnsPerHost: 1, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second, Proxy: func(r *http.Request) (*url.URL, error) {
		if catalog == nil {
			return nil, nil
		}
		return catalog().requestProxy(r.Context())
	}}
	foreignClient := &http.Client{Transport: foreignTransport, Timeout: 3 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("音源重定向次数过多")
		}
		return foreignAudioURL(r.URL)
	}}
	return &Media{background: make(chan struct{}, 1), covers: make(chan struct{}, 1), foreignClient: foreignClient, playing: make(chan struct{}, 2), Catalog: catalog, Directory: directory, FFmpeg: ffmpeg, prepare: make(chan struct{}, 1), client: client}, nil
}
func publicAudioIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip) && !netip.MustParsePrefix("198.18.0.0/15").Contains(ip)
}
func publicAudioDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(address)
	if e != nil {
		return nil, e
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if e != nil {
		return nil, e
	}
	if len(ips) == 0 {
		return nil, errors.New("音源地址无法解析")
	}
	for _, ip := range ips {
		if !publicAudioIP(ip) {
			return nil, errors.New("音源地址指向本地或保留网络")
		}
	}
	var last error
	dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}
func (m *Media) Close() { m.client.CloseIdleConnections(); m.foreignClient.CloseIdleConnections() }
func (m *Media) Prepare(ctx context.Context, ref Reference, expectedMS int64, tracks ...Track) (path string, loudness audio.Loudness, actual *Track, err error) {
	m.prepareMu.Lock()
	m.foreground++
	if m.prefetchCancel != nil {
		m.prefetchCancel()
	}
	m.prepareMu.Unlock()
	defer func() { m.prepareMu.Lock(); m.foreground--; m.prepareMu.Unlock() }()
	return m.prepareTrack(ctx, ref, expectedMS, tracks...)
}

var errPrefetchYielded = errors.New("preload yielded to foreground preparation")

func (m *Media) prepareAhead(ctx context.Context, ref Reference, expectedMS int64, tracks ...Track) (path string, loudness audio.Loudness, actual *Track, err error) {
	select {
	case m.background <- struct{}{}:
		defer func() { <-m.background }()
	case <-ctx.Done():
		return "", loudness, nil, ctx.Err()
	}
	m.prepareMu.Lock()
	if m.foreground > 0 {
		m.prepareMu.Unlock()
		return "", loudness, nil, errPrefetchYielded
	}
	work, cancel := context.WithCancel(ctx)
	m.prefetchCancel = cancel
	m.prepareMu.Unlock()
	defer func() { cancel(); m.prepareMu.Lock(); m.prefetchCancel = nil; m.prepareMu.Unlock() }()
	path, loudness, actual, err = m.prepareTrack(work, ref, expectedMS, tracks...)
	if ctx.Err() == nil && work.Err() == context.Canceled {
		err = errPrefetchYielded
	}
	return
}

func (m *Media) prepareTrack(ctx context.Context, ref Reference, expectedMS int64, tracks ...Track) (path string, loudness audio.Loudness, actual *Track, err error) {
	reportPreparation(ctx, "等待音频准备资源")
	started := time.Now()
	var downloadTime, analysisTime time.Duration
	defer func() {
		slog.Info("音频准备耗时", "provider", ref.Provider, "track_id", ref.ID, "total_ms", time.Since(started).Milliseconds(), "download_ms", downloadTime.Milliseconds(), "analysis_ms", analysisTime.Milliseconds(), "ok", err == nil)
	}()
	select {
	case m.prepare <- struct{}{}:
		defer func() { <-m.prepare }()
	case <-ctx.Done():
		return "", loudness, nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	catalog := m.Catalog()
	proxy, proxyErr := catalog.requestProxy(ctx)
	if proxyErr != nil {
		return "", loudness, nil, proxyErr
	}
	ctx = context.WithValue(ctx, musicProxyKey{}, &musicProxy{url: proxy})
	if expectedMS <= 0 {
		reportPreparation(ctx, "正在读取歌曲元数据")
		collection, e := catalog.Read(ctx, ref)
		if e != nil {
			return "", loudness, nil, e
		}
		if len(collection.Tracks) == 1 {
			expectedMS = collection.Tracks[0].DurationMS
		}
	}
	var downloadError error
	decoded := false
	attemptedDownload := false
	var e error
	for sources, sourceErr := range catalog.audioBatches(ctx, ref, tracks...) {
		if sourceErr != nil {
			downloadError = sourceErr
			continue
		}
		for _, source := range sources {
			phase := time.Now()
			reportPreparation(ctx, "元数据已确定，正在下载完整音频 · "+providers[source.Provider])
			attemptedDownload = true
			path, e = m.download(ctx, source)
			downloadTime += time.Since(phase)
			if e != nil {
				downloadError = e
				continue
			}
			decoded = true
			phase = time.Now()
			reportPreparation(ctx, "音频已下载，正在检查时长与分析响度")
			loudness, e = audio.Analyze(ctx, m.FFmpeg, path, -16, -1)
			analysisTime += time.Since(phase)
			duration := expectedMS
			if source.Track != nil && source.Track.DurationMS > 0 {
				duration = source.Track.DurationMS
			}
			if e == nil && !completeDuration(loudness.DurationMS, duration) {
				err = SourceError("音源时长短于歌曲信息，可能是试听或不完整文件，已停止播放")
				e = err
			}
			if e == nil {
				return path, loudness, source.Track, nil
			}
			_ = os.Remove(path)
			path = ""
		}
	}
	if ctx.Err() != nil {
		return "", loudness, nil, ctx.Err()
	}
	if err != nil {
		return "", loudness, nil, err
	}
	if !decoded && downloadError != nil {
		var u *url.Error
		if errors.As(downloadError, &u) {
			downloadError = u.Err
		}
		if !attemptedDownload {
			return "", loudness, nil, fmt.Errorf("音源解析失败：%w", downloadError)
		}
		return "", loudness, nil, fmt.Errorf("完整音频下载失败：%w", downloadError)
	}
	return "", loudness, nil, errors.New("未获取到可解码的完整音频，请更换音源或稍后重试")
}

func completeDuration(decodedMS, expectedMS int64) bool {
	// Metadata can be rounded; allow at most six seconds, never a 30-second preview.
	tolerance := min(int64(6000), max(int64(3000), expectedMS/100))
	return decodedMS > 0 && (expectedMS <= 0 || expectedMS-decodedMS <= tolerance)
}
func (m *Media) download(ctx context.Context, source AudioSource) (string, error) {
	if extractedProvider(source.Provider) {
		return m.downloadOnce(ctx, source)
	}
	for attempt := 0; attempt < 2; attempt++ {
		path, err := m.downloadOnce(ctx, source)
		if err == nil {
			return path, nil
		}
		var network net.Error
		transient := errors.Is(err, io.ErrUnexpectedEOF) || (errors.As(err, &network) && network.Timeout())
		if attempt == 1 || !transient || ctx.Err() != nil {
			return "", err
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	return "", errors.New("音频下载未完成")
}
func (m *Media) downloadOnce(ctx context.Context, source AudioSource) (path string, err error) {
	req, e := http.NewRequestWithContext(ctx, "GET", source.URL, nil)
	if e != nil {
		return "", e
	}
	if req.URL.User != nil || (req.URL.Scheme != "https" && req.URL.Scheme != "http") {
		return "", errors.New("音源链接无效")
	}
	for key, value := range source.Headers {
		req.Header.Set(key, value)
	}
	client := m.client
	if domesticProviderName(source.Provider) {
		route := source.domestic
		if route == nil {
			var err error
			route, err = m.Catalog().domesticRoute(ctx)
			if err != nil {
				return "", err
			}
		}
		if route.proxy != "" {
			copy := *m.client
			copy.Transport = route.transport
			client = &copy
		}
	}
	if extractedProvider(source.Provider) {
		if e = foreignAudioURL(req.URL); e != nil {
			return "", e
		}
		proxy, err := m.Catalog().requestProxy(ctx)
		if err != nil {
			return "", err
		}
		if proxy != nil {
			client = m.foreignClient
		}
	}
	const maxBytes = 256 << 20
	const chunkBytes int64 = 512 << 10
	chunked := extractedProvider(source.Provider)
	file, e := os.CreateTemp(m.Directory, "track-*")
	if e != nil {
		return "", e
	}
	path = file.Name()
	defer func() {
		file.Close()
		if err != nil {
			os.Remove(file.Name())
		}
	}()
	var offset, total int64 = 0, -1
	validator, validatorHeader := "", ""
	for {
		var size int64
		complete := false
		for attempt := 0; attempt < 2; attempt++ {
			part := req.Clone(ctx)
			if chunked {
				part.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+chunkBytes-1))
				if validator != "" {
					part.Header.Set("If-Range", validator)
				}
			}
			response, requestErr := client.Do(part)
			if requestErr == nil {
				func() {
					defer response.Body.Close()
					if response.StatusCode == 200 && offset == 0 {
						if response.ContentLength > maxBytes {
							requestErr = errors.New("单曲音频超过 256 MiB")
							return
						}
						size, requestErr = io.Copy(file, io.LimitReader(response.Body, maxBytes+1))
						if requestErr == nil && (size == 0 || size > maxBytes) {
							requestErr = errors.New("音源为空或超出大小限制")
						}
						complete = true
						return
					}
					if !chunked || response.StatusCode != 206 {
						requestErr = fmt.Errorf("音源返回 HTTP %d，未提供有效字节范围", response.StatusCode)
						return
					}
					var start, end, length int64
					raw := response.Header.Get("Content-Range")
					n, e := fmt.Sscanf(raw, "bytes %d-%d/%d", &start, &end, &length)
					if e != nil || n != 3 || raw != fmt.Sprintf("bytes %d-%d/%d", start, end, length) || start != offset || end < start || end-start+1 > chunkBytes || length <= end || length > maxBytes || (total >= 0 && length != total) {
						requestErr = errors.New("音源分段范围或总长度不一致")
						return
					}
					if offset == 0 {
						validatorHeader = "ETag"
						validator = response.Header.Get(validatorHeader)
						if validator == "" || strings.HasPrefix(validator, "W/") {
							validatorHeader = "Last-Modified"
							validator = response.Header.Get(validatorHeader)
						}
						if validator == "" {
							requestErr = errors.New("音源未提供分段完整性校验信息")
							return
						}
						total = length
					} else if response.Header.Get(validatorHeader) != validator {
						requestErr = errors.New("音源在下载过程中发生变化")
						return
					}
					expected := end - start + 1
					size, requestErr = io.Copy(file, io.LimitReader(response.Body, expected+1))
					if requestErr == nil && size != expected {
						requestErr = io.ErrUnexpectedEOF
					}
				}()
			}
			if requestErr == nil {
				break
			}
			var network net.Error
			transient := errors.Is(requestErr, io.ErrUnexpectedEOF) || (errors.As(requestErr, &network) && network.Timeout())
			if !chunked || attempt == 1 || !transient || ctx.Err() != nil {
				return "", requestErr
			}
			// Retry only the interrupted range, never append a partial range twice.
			if e = file.Truncate(offset); e != nil {
				return "", e
			}
			if _, e = file.Seek(offset, io.SeekStart); e != nil {
				return "", e
			}
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return "", ctx.Err()
			case <-timer.C:
			}
		}
		offset += size
		if complete || offset == total {
			break
		}
	}
	if e = file.Close(); e != nil {
		return "", e
	}
	return path, nil
}

// A proxy resolves DNS at its exit. Only extractor-owned audio CDNs may use it;
// arbitrary provider URLs still pass through publicAudioDial and cannot reach the proxy.
func foreignAudioURL(u *url.URL) error {
	host := strings.ToLower(u.Hostname())
	if u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("国外音源链接无效")
	}
	for _, domain := range []string{"googlevideo.com", "sndcdn.com", "bcbits.com", "bandcamp.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return nil
		}
	}
	return errors.New("国外音源未指向支持的平台音频 CDN")
}

type preparationProgressKey struct{}

func withPreparationProgress(ctx context.Context, report func(string)) context.Context {
	return context.WithValue(ctx, preparationProgressKey{}, report)
}
func reportPreparation(ctx context.Context, stage string) {
	if report, ok := ctx.Value(preparationProgressKey{}).(func(string)); ok {
		report(stage)
	}
}
