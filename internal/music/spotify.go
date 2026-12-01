package music

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Spotify public metadata uses an anonymous web session. No user account,
// preview audio, or unbounded metadata cache is involved.
type spotifySession struct {
	gate             chan struct{}
	client           *http.Client
	token, version   string
	expires, retryAt time.Time
	hashes           map[string]string
}

func (c *Catalog) initSpotify() {
	jar, _ := cookiejar.New(nil)
	c.spotify = spotifySession{gate: make(chan struct{}, 1), client: &http.Client{Jar: jar, Timeout: 25 * time.Second, Transport: &http.Transport{Proxy: func(r *http.Request) (*url.URL, error) { return c.requestProxy(r.Context()) }, MaxIdleConns: 4, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second}, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return SourceError("Spotify 重定向次数过多")
		}
		return spotifyURL(r.URL)
	}}}
}
func spotifyURL(u *url.URL) error {
	if u.Scheme != "https" || u.Port() != "" || u.User != nil {
		return SourceError("Spotify 服务地址无效")
	}
	switch u.Hostname() {
	case "open.spotify.com", "open.spotifycdn.com", "api-partner.spotify.com", "code.thetadev.de":
		return nil
	}
	return SourceError("Spotify 服务地址无效")
}
func (c *Catalog) spotifyRequest(ctx context.Context, method, raw string, body any, authorize bool) ([]byte, int, error) {
	var data []byte
	if body != nil {
		var e error
		data, e = json.Marshal(body)
		if e != nil {
			return nil, 0, e
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, raw, bytes.NewReader(data))
	if e != nil {
		return nil, 0, e
	}
	if e = spotifyURL(req.URL); e != nil {
		return nil, 0, e
	}
	req.Header.Set("User-Agent", "Mozilla/5.0") // Spotify's mobile public web player.
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authorize {
		req.Header.Set("Authorization", "Bearer "+c.spotify.token)
		req.Header.Set("Spotify-App-Version", c.spotify.version)
	}
	response, e := c.spotify.client.Do(req)
	if e != nil {
		reason := "连接失败，请检查代理和网络出口"
		var dns *net.DNSError
		var timeout net.Error
		switch {
		case errors.Is(e, context.Canceled):
			reason = "请求已取消"
		case errors.As(e, &dns):
			reason = "DNS 解析失败"
		case errors.As(e, &timeout) && timeout.Timeout():
			reason = "连接或响应超时，请检查代理"
		}
		return nil, 0, SourceError("Spotify 元数据请求失败（" + req.URL.Hostname() + "）：" + reason)
	}
	defer response.Body.Close()
	if response.StatusCode == 429 {
		seconds, _ := strconv.Atoi(response.Header.Get("Retry-After"))
		seconds = max(60, min(seconds, 1800))
		c.spotify.retryAt = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	if response.StatusCode != 200 {
		return nil, response.StatusCode, SourceError(fmt.Sprintf("Spotify 返回 HTTP %d，请稍后重试", response.StatusCode))
	}
	data, e = io.ReadAll(io.LimitReader(response.Body, (16<<20)+1))
	if e != nil || len(data) > 16<<20 {
		return nil, 200, SourceError("Spotify 响应不完整或超过大小限制")
	}
	return data, 200, nil
}

var spotifyConfigRE = regexp.MustCompile(`<script id="appServerConfig"[^>]*>([^<]+)</script>`)
var spotifyScriptRE = regexp.MustCompile(`https://open\.spotifycdn\.com/cdn/build/mobile-web-player/mobile-web-player\.[A-Za-z0-9]+\.js`)
var spotifyHashesRE = regexp.MustCompile(`"(queryPlaylist|queryTrack|findTracks)","query","([0-9a-f]{64})"`)

func spotifyOTP(secret []byte, now time.Time) string {
	var key strings.Builder
	for i, b := range secret {
		key.WriteString(strconv.Itoa(int(b) ^ ((i % 33) + 9)))
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(now.Unix()/30))
	h := hmac.New(sha1.New, []byte(key.String()))
	h.Write(counter[:])
	digest := h.Sum(nil)
	offset := digest[len(digest)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(digest[offset:offset+4])&0x7fffffff)%1000000)
}
func (c *Catalog) spotifyAuth(ctx context.Context) error {
	page, _, e := c.spotifyRequest(ctx, "GET", "https://open.spotify.com", nil, false)
	if e != nil {
		return e
	}
	match := spotifyConfigRE.FindSubmatch(page)
	if len(match) != 2 {
		return SourceError("Spotify 网页结构已变化，无法初始化匿名会话")
	}
	configBytes, e := base64.StdEncoding.DecodeString(string(match[1]))
	if e != nil {
		return SourceError("Spotify 网页配置无效")
	}
	var config struct {
		Version string `json:"clientVersion"`
	}
	if e = json.Unmarshal(configBytes, &config); e != nil || config.Version == "" {
		return SourceError("Spotify 网页配置无效")
	}
	scriptURL := spotifyScriptRE.Find(page)
	if len(scriptURL) == 0 {
		return SourceError("Spotify 未提供公开网页查询定义")
	}
	script, _, e := c.spotifyRequest(ctx, "GET", string(scriptURL), nil, false)
	if e != nil {
		return e
	}
	hashes := map[string]string{}
	for _, m := range spotifyHashesRE.FindAllSubmatch(script, -1) {
		hashes[string(m[1])] = string(m[2])
	}
	if len(hashes) != 3 {
		return SourceError("Spotify 公开查询定义已变化")
	}
	secretJSON, _, e := c.spotifyRequest(ctx, "GET", "https://code.thetadev.de/ThetaDev/spotify-secrets/raw/branch/main/secrets/secretDict.json", nil, false)
	if e != nil {
		return e
	}
	var secrets map[string][]byte
	if len(secretJSON) > 64<<10 || json.Unmarshal(secretJSON, &secrets) != nil {
		return SourceError("Spotify 公开客户端验证参数无效")
	}
	version := 0
	var secret []byte
	for k, v := range secrets {
		n, _ := strconv.Atoi(k)
		if n > version && n < 1000000 && len(v) > 0 && len(v) <= 256 {
			version, secret = n, v
		}
	}
	if version == 0 {
		return SourceError("Spotify 公开客户端验证参数缺失")
	}
	otp := spotifyOTP(secret, time.Now())
	query := url.Values{"reason": {"init"}, "productType": {"web-player"}, "totp": {otp}, "totpServer": {otp}, "totpVer": {strconv.Itoa(version)}}
	tokenJSON, _, e := c.spotifyRequest(ctx, "GET", "https://open.spotify.com/api/token?"+query.Encode(), nil, false)
	if e != nil {
		return e
	}
	var token struct {
		Token     string `json:"accessToken"`
		Expires   int64  `json:"accessTokenExpirationTimestampMs"`
		Anonymous bool   `json:"isAnonymous"`
	}
	if json.Unmarshal(tokenJSON, &token) != nil || token.Token == "" || token.Expires <= time.Now().UnixMilli() {
		return SourceError("Spotify 未授予有效的匿名会话")
	}
	c.spotify.token, c.spotify.version, c.spotify.hashes = token.Token, config.Version, hashes
	c.spotify.expires = time.UnixMilli(token.Expires).Add(-30 * time.Second)
	return nil
}
func (c *Catalog) spotifyQuery(ctx context.Context, operation string, variables any, out any) error {
	select {
	case c.spotify.gate <- struct{}{}:
		defer func() { <-c.spotify.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if time.Now().Before(c.spotify.retryAt) {
		return SourceError("Spotify 请求受限，请稍后重试")
	}
	for attempt := 0; attempt < 2; attempt++ {
		if c.spotify.token == "" || time.Now().After(c.spotify.expires) {
			if e := c.spotifyAuth(ctx); e != nil {
				return e
			}
		}
		payload := map[string]any{"operationName": operation, "variables": variables, "extensions": map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": c.spotify.hashes[operation]}}}
		data, status, e := c.spotifyRequest(ctx, "POST", "https://api-partner.spotify.com/pathfinder/v1/query", payload, true)
		if status == 401 && attempt == 0 {
			c.spotify.token = ""
			continue
		}
		if e != nil {
			return e
		}
		var envelope struct {
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		if json.Unmarshal(data, &envelope) != nil {
			return SourceError("Spotify 返回了无效的数据")
		}
		if len(envelope.Errors) > 0 {
			if attempt == 0 && strings.Contains(envelope.Errors[0].Message, "PersistedQueryNotFound") {
				c.spotify.token = ""
				continue
			}
			return SourceError("Spotify 未返回可读取的公开内容")
		}
		if e = json.Unmarshal(data, out); e != nil {
			return SourceError("Spotify 返回了无效的音乐信息")
		}
		return nil
	}
	return SourceError("Spotify 匿名会话刷新失败")
}

type spotifyArtists struct {
	Items []struct {
		Profile struct {
			Name string `json:"name"`
		} `json:"profile"`
	} `json:"items"`
}
type spotifyTrack struct {
	Type         string         `json:"__typename"`
	ID           string         `json:"id"`
	URI          string         `json:"uri"`
	Name         string         `json:"name"`
	Artists      spotifyArtists `json:"artists"`
	FirstArtist  spotifyArtists `json:"firstArtist"`
	OtherArtists spotifyArtists `json:"otherArtists"`
	Duration     struct {
		MS int64 `json:"totalMilliseconds"`
	} `json:"duration"`
	Album struct {
		Name  string `json:"name"`
		Cover struct {
			Sources []struct {
				URL   string `json:"url"`
				Width int    `json:"width"`
			} `json:"sources"`
		} `json:"coverArt"`
	} `json:"albumOfTrack"`
}

func (s spotifyTrack) track() (Track, error) {
	ref, e := Identify(s.URI, "spotify", "track")
	if e != nil || s.Type != "Track" || s.Name == "" || s.Duration.MS < 0 {
		return Track{}, SourceError("Spotify 歌单包含无法识别或不可读取的歌曲")
	}
	if s.ID != "" && s.ID != ref.ID {
		return Track{}, SourceError("Spotify 返回的歌曲身份不一致")
	}
	ref.URL = "https://open.spotify.com/track/" + ref.ID
	t := Track{Reference: ref, Title: s.Name, Album: s.Album.Name, DurationMS: s.Duration.MS, Artists: []string{}}
	artists := s.Artists.Items
	if len(artists) == 0 {
		artists = append(s.FirstArtist.Items, s.OtherArtists.Items...)
	}
	for _, a := range artists {
		if a.Profile.Name != "" {
			t.Artists = append(t.Artists, a.Profile.Name)
		}
	}
	width := -1
	for _, cover := range s.Album.Cover.Sources {
		if cover.Width > width && httpURL(cover.URL) {
			t.Cover = cover.URL
			width = cover.Width
		}
	}
	if len(t.Artists) == 0 {
		return Track{}, SourceError("Spotify 未返回歌曲作者信息")
	}
	return t, nil
}
func (c *Catalog) readSpotify(ctx context.Context, ref Reference) (Collection, error) {
	collection := Collection{Reference: ref, Tracks: []Track{}}
	if ref.Kind == "track" {
		var result struct {
			Data struct {
				Track spotifyTrack `json:"trackUnion"`
			} `json:"data"`
		}
		if e := c.spotifyQuery(ctx, "queryTrack", map[string]any{"uri": "spotify:track:" + ref.ID, "includeVideoAssociations": false}, &result); e != nil {
			return collection, e
		}
		track, e := result.Data.Track.track()
		if e != nil {
			return collection, e
		}
		if track.Reference.ID != ref.ID {
			return collection, SourceError("Spotify 返回了不同的歌曲")
		}
		collection.Title = track.Title
		collection.Tracks = []Track{track}
		collection.Total = 1
		collection.Complete = true
		return collection, nil
	}
	for offset := 0; ; {
		var result struct {
			Data struct {
				Playlist struct {
					ID      string `json:"id"`
					Name    string `json:"name"`
					Content struct {
						Total  *int `json:"totalCount"`
						Paging struct {
							Next *int `json:"nextOffset"`
						} `json:"pagingInfo"`
						Items []struct {
							Item struct {
								Data spotifyTrack `json:"data"`
							} `json:"itemV2"`
						} `json:"items"`
					} `json:"content"`
				} `json:"playlistV2"`
			} `json:"data"`
		}
		if e := c.spotifyQuery(ctx, "queryPlaylist", map[string]any{"uri": "spotify:playlist:" + ref.ID, "limit": 100, "offset": offset}, &result); e != nil {
			return collection, e
		}
		p := result.Data.Playlist
		content := p.Content
		if p.ID != ref.ID || p.Name == "" || content.Total == nil || *content.Total < 0 || *content.Total > MaxQueueTracks {
			return collection, SourceError("Spotify 歌单不可读取或超过 10000 首")
		}
		if offset == 0 {
			collection.Title = p.Name
			collection.Total = *content.Total
		} else if collection.Total != *content.Total {
			return collection, SourceError("Spotify 歌单在读取过程中发生变化，请重新导入")
		}
		for _, item := range content.Items {
			track, e := item.Item.Data.track()
			if e != nil {
				return collection, e
			}
			collection.Tracks = append(collection.Tracks, track)
		}
		if len(collection.Tracks) > collection.Total {
			return collection, SourceError("Spotify 歌单曲目数量不一致")
		}
		if len(collection.Tracks) == collection.Total {
			collection.Complete = true
			return collection, nil
		}
		if len(content.Items) == 0 || content.Paging.Next == nil || *content.Paging.Next != len(collection.Tracks) || *content.Paging.Next <= offset {
			return collection, SourceError("Spotify 未返回完整歌单")
		}
		offset = *content.Paging.Next
	}
}
func (c *Catalog) searchSpotify(ctx context.Context, query string, page int) ([]Track, error) {
	var result struct {
		Data struct {
			Search struct {
				Tracks struct {
					Items []struct {
						Item struct {
							Data spotifyTrack `json:"data"`
						} `json:"item"`
					} `json:"items"`
				} `json:"tracksV2"`
			} `json:"searchV2"`
		} `json:"data"`
	}
	if e := c.spotifyQuery(ctx, "findTracks", map[string]any{"query": query, "offset": (page - 1) * 20, "limit": 20}, &result); e != nil {
		return nil, e
	}
	tracks := []Track{}
	for _, item := range result.Data.Search.Tracks.Items {
		track, e := item.Item.Data.track()
		if e != nil {
			return nil, e
		}
		tracks = append(tracks, track)
	}
	return tracks, nil
}
func normalizedMusicText(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func matchingScore(original, candidate Track) float64 {
	if !matchingIdentity(original, candidate) || original.DurationMS <= 0 || candidate.DurationMS <= 0 {
		return -1
	}
	delta := math.Abs(float64(candidate.DurationMS - original.DurationMS))
	tolerance := math.Max(6000, float64(original.DurationMS)*.03)
	if delta > tolerance {
		return -1
	}
	return 1 - delta/tolerance
}
func matchingIdentity(original, candidate Track) bool {
	title := normalizedMusicText(original.Title)
	if title == "" || !strings.Contains(normalizedMusicText(candidate.Title), title) || len(original.Artists) == 0 {
		return false
	}
	for _, artist := range original.Artists {
		if !strings.Contains(normalizedMusicText(candidate.Title+strings.Join(candidate.Artists, " ")), normalizedMusicText(artist)) {
			return false
		}
	}
	words := func(s string) string {
		return " " + strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ") + " "
	}
	originalWords, candidateWords := words(original.Title), words(candidate.Title)
	for _, variant := range []string{"live", "remix", "cover", "karaoke", "instrumental", "slowed", "sped", "nightcore", "8d"} {
		if strings.Contains(candidateWords, " "+variant+" ") && !strings.Contains(originalWords, " "+variant+" ") {
			return false
		}
	}
	return true
}
func (c *Catalog) audioSpotify(ctx context.Context, ref Reference) ([]AudioSource, error) {
	for sources, err := range c.audioBatches(ctx, ref) {
		if err == nil && len(sources) > 0 {
			return sources, nil
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, SourceError("未找到歌名、歌手和时长均匹配的完整音源，请手动选择歌曲")
}

func (c *Catalog) matchTrack(ctx context.Context, original Track, provider string) ([]AudioSource, error) {
	query := strings.Join(original.Artists, " ") + " " + original.Title
	if provider == "youtube" || provider == "youtube_music" {
		query += " audio"
	}
	candidates, e := c.Search(ctx, provider, query, 1)
	if e != nil {
		return nil, e
	}
	best := -1
	score := -1.0
	for i, candidate := range candidates {
		if s := matchingScore(original, candidate); s > score {
			best, score = i, s
		}
	}
	// Search often already returned a verified duration. Only fetch missing
	// details when no candidate satisfies the existing identity/version checks.
	if best < 0 {
		details := 0
		for i := range candidates {
			if candidates[i].DurationMS > 0 || !matchingIdentity(original, candidates[i]) || details >= 3 {
				continue
			}
			details++
			if result, err := c.Read(ctx, candidates[i].Reference); err == nil && len(result.Tracks) == 1 {
				candidates[i] = result.Tracks[0]
				if matchingScore(original, candidates[i]) >= 0 {
					best = i
					break
				}
			}
		}
	}
	if best < 0 {
		return nil, SourceError("该平台没有可确认版本与时长的匹配歌曲")
	}
	actual := candidates[best]
	sources, e := c.Audio(ctx, actual.Reference)
	if e != nil {
		return nil, e
	}
	for i := range sources {
		sources[i].Track = &actual
	}
	return sources, nil
}
