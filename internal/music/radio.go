package music

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"ts-aio/internal/audio"
	"unicode"
)

type RadioStation struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Country  string `json:"country"`
	Language string `json:"language"`
	Tags     string `json:"tags"`
	Homepage string `json:"homepage"`
	Stream   string `json:"-"`
	Domestic bool   `json:"-"`
}

func (s RadioStation) Track() Track {
	return Track{Reference: Reference{Provider: "radio", Kind: "track", ID: s.ID}, Title: s.Name, Artists: []string{s.Country, s.Language}, Album: "广播直播"}
}

// Small verified presets remain usable even when the community directory is down.
var radioPresets = []RadioStation{
	{ID: "qt4938", Name: "江苏经典流行音乐广播", Country: "中国", Language: "中文", Tags: "流行 音乐", Homepage: "https://www.qingting.fm/radios/4938", Stream: "https://lhttp.qtfm.cn/live/4938/64k.mp3", Domestic: true},
	{ID: "cnr1", Name: "CNR-1 中国之声", Country: "中国", Language: "中文", Tags: "新闻", Homepage: "https://www.cnr.cn/", Stream: "https://lhttp.qtfm.cn/live/15318317/64k.mp3", Domestic: true},
	{ID: "sztraffic", Name: "深圳交通广播 FM106.2", Country: "中国", Language: "中文", Tags: "交通 路况", Homepage: "https://www.sztv.com.cn/", Stream: "https://lhttp.qtfm.cn/live/1272/64k.mp3", Domestic: true},
	{ID: "groovesalad", Name: "SomaFM Groove Salad", Country: "美国", Language: "英语", Tags: "ambient chill", Homepage: "https://somafm.com/groovesalad/", Stream: "https://ice2.somafm.com/groovesalad-128-mp3"},
	{ID: "dronezone", Name: "SomaFM Drone Zone", Country: "美国", Language: "英语", Tags: "ambient", Homepage: "https://somafm.com/dronezone/", Stream: "https://ice2.somafm.com/dronezone-128-mp3"},
}

func (c *Catalog) radioDirectory(ctx context.Context, path string) ([]RadioStation, error) {
	for _, host := range []string{"de1.api.radio-browser.info", "nl1.api.radio-browser.info"} {
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+host+"/json/stations/"+path, nil)
		req.Header.Set("User-Agent", "TS-AIO/1.0")
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = func(r *http.Request) (*url.URL, error) { return c.requestProxy(r.Context()) }
		client := &http.Client{Timeout: 15 * time.Second, Transport: transport}
		res, e := client.Do(req)
		if e != nil {
			transport.CloseIdleConnections()
			continue
		}
		var rows []struct {
			ID       string `json:"stationuuid"`
			Name     string `json:"name"`
			Country  string `json:"country"`
			Code     string `json:"countrycode"`
			Language string `json:"language"`
			Tags     string `json:"tags"`
			Homepage string `json:"homepage"`
			URL      string `json:"url_resolved"`
			Codec    string `json:"codec"`
			HLS      int    `json:"hls"`
			OK       int    `json:"lastcheckok"`
		}
		e = json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&rows)
		res.Body.Close()
		transport.CloseIdleConnections()
		if e != nil || res.StatusCode != 200 {
			continue
		}
		out := []RadioStation{}
		for _, r := range rows {
			if r.OK != 1 || r.HLS != 0 || !httpURL(r.URL) {
				continue
			}
			switch strings.ToUpper(r.Codec) {
			case "MP3", "AAC", "AAC+", "OGG", "OPUS", "VORBIS":
			default:
				continue
			}
			if _, e := validateReference(Reference{Provider: "radio", Kind: "track", ID: r.ID}, "", ""); e != nil {
				continue
			}
			out = append(out, RadioStation{ID: r.ID, Name: r.Name, Country: r.Country, Language: r.Language, Tags: r.Tags, Homepage: r.Homepage, Stream: r.URL, Domestic: r.Code == "CN"})
		}
		return out, nil
	}
	return nil, SourceError("电台目录网络请求失败，请先选择常用台")
}
func (c *Catalog) Radios(ctx context.Context, query string) ([]RadioStation, error) {
	if strings.TrimSpace(query) == "" {
		return append([]RadioStation{}, radioPresets...), nil
	}
	if len(query) > 100 {
		return nil, SourceError("电台搜索词过长")
	}
	// Prefer verified presets for matching names; community entries may duplicate or mislabel a stream.
	matches := []RadioStation{}
	for _, s := range radioPresets {
		if radioNameMatches(s.Name, query) {
			matches = append(matches, s)
		}
	}
	if len(matches) > 0 {
		return matches, nil
	}
	return c.radioDirectory(ctx, "search?"+url.Values{"name": {query}, "hidebroken": {"true"}, "is_https": {"true"}, "order": {"clickcount"}, "reverse": {"true"}, "limit": {"60"}}.Encode())
}
func (c *Catalog) RadioStation(ctx context.Context, id string) (RadioStation, error) {
	if _, e := validateReference(Reference{Provider: "radio", Kind: "track", ID: id}, "", ""); e != nil {
		return RadioStation{}, e
	}
	for _, s := range radioPresets {
		if s.ID == id {
			return s, nil
		}
	}
	if len(id) != 36 {
		return RadioStation{}, SourceError("请选择有效台号")
	}
	rows, e := c.radioDirectory(ctx, "byuuid/"+url.PathEscape(id))
	if e != nil {
		return RadioStation{}, e
	}
	if len(rows) != 1 {
		return RadioStation{}, SourceError("电台已失效，或只提供暂不支持的 HLS 串流")
	}
	return rows[0], nil
}

// Idle reads abort after 20 seconds. The reader supplies bytes, never a network URL to FFmpeg.
type radioReader struct{ io.ReadCloser }

func (r radioReader) Read(b []byte) (int, error) {
	timer := time.AfterFunc(20*time.Second, func() { r.Close() })
	defer timer.Stop()
	return r.ReadCloser.Read(b)
}
func (m *Media) openRadio(ctx context.Context, s RadioStation) (io.ReadCloser, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", s.Stream, nil)
	if e != nil {
		return nil, e
	}
	if !httpURL(s.Stream) {
		return nil, SourceError("电台地址无效")
	}
	req.Header.Set("User-Agent", "TS-AIO/1.0")
	req.Header.Set("Icy-MetaData", "0")
	transport := domesticTransport.Clone()
	if !s.Domestic {
		proxy, e := m.Catalog().requestProxy(ctx)
		if e != nil {
			return nil, e
		}
		if proxy != nil {
			transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		}
		transport.Proxy = func(req *http.Request) (*url.URL, error) {
			// Validate each destination before allowing a proxy to resolve it remotely.
			if e := publicRadioURL(req.Context(), req.URL); e != nil {
				return nil, e
			}
			return proxy, nil
		}
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !httpURL(req.URL.String()) {
			return SourceError("电台重定向无效")
		}
		return nil
	}}
	res, e := client.Do(req)
	transport.CloseIdleConnections()
	if e != nil {
		return nil, SourceError("电台连接失败，请更换电台或检查代理")
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return nil, SourceError("电台未返回有效串流")
	}
	return radioReader{res.Body}, nil
}

var errRadioTurnEnded = errors.New("电台已让出播放时间")

func (r *botRun) playRadio(ctx context.Context, m *Media, item QueueTrack, channel int64, send func([]byte) error) (audio.Stats, error) {
	station, e := m.Catalog().RadioStation(ctx, item.Track.Reference.ID)
	if e != nil {
		return audio.Stats{}, e
	}
	body, e := m.openRadio(ctx, station)
	if e != nil {
		return audio.Stats{}, e
	}
	defer body.Close()
	// Radio has no finite file, loudness scan, prefetch or crossfade.
	stats, e := audio.PlaySequence(ctx, audio.SequenceTrack{ID: item.ID, Input: body}, r.control, audio.Options{FFmpeg: m.FFmpeg}, nil, func(packet []byte, pos audio.Position) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if e := r.checkPlayback(channel); e != nil {
			return e
		}
		if !r.radioDeadline.IsZero() && !time.Now().Before(r.radioDeadline) {
			return errRadioTurnEnded
		}
		if r.playback.State != "playing" {
			r.playback.State = "playing"
			r.playback.Stage = "广播直播"
			r.wakeMetadataLocked()
		}
		r.playback.PositionMS = pos.PositionMS
		if e := send(packet); e != nil {
			return e
		}
		r.monitorPacketLocked(packet)
		return nil
	})
	if ctx.Err() != nil {
		return stats, ctx.Err()
	}
	if errors.Is(e, errRadioTurnEnded) {
		return stats, e
	}
	if e != nil {
		return stats, SourceError("电台串流中断或格式不支持，请重新选台")
	}
	return stats, errors.New("电台已结束串流，请重新选台")
}

func publicRadioURL(ctx context.Context, u *url.URL) error {
	if !httpURL(u.String()) {
		return SourceError("电台地址无效")
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if e != nil {
		return e
	}
	if len(ips) == 0 {
		return SourceError("电台地址无法解析")
	}
	for _, ip := range ips {
		if !publicAudioIP(ip) {
			return SourceError("电台地址指向本地或保留网络")
		}
	}
	return nil
}

func radioNameMatches(name, query string) bool {
	normalize := func(s string) string {
		s = strings.NewReplacer("廣", "广", "臺", "台", "國", "国", "聲", "声", "頻", "频", "樂", "乐").Replace(strings.ToLower(s))
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, s)
	}
	name = normalize(name)
	parts := strings.Fields(query)
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		part = normalize(part)
		if part == "" || !strings.Contains(name, part) {
			return false
		}
	}
	return true
}
