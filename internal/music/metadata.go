package music

import (
	"bytes"
	"context"
	"crypto/md5" // TeamSpeak's avatar protocol identifies content by MD5.
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	ts "github.com/honeybbq/teamspeak-go"
	"github.com/honeybbq/teamspeak-go/commands"
)

func songMetadata(p Playback) (description, cover string) {
	description = "待机"
	if p.Current == nil {
		return
	}
	state := "准备播放"
	if p.State == "playing" {
		state = "正在播放"
	}
	if p.Paused {
		state = "已暂停"
	}
	description = state + "：" + p.Current.Track.Title
	if len(p.Current.Track.Artists) > 0 {
		description += "-" + strings.Join(p.Current.Track.Artists, " / ")
	}
	description = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, description)
	// TS descriptions are limited to 200 UTF-8 bytes.
	if len(description) > 200 {
		description = description[:197]
		for !utf8.ValidString(description) {
			description = description[:len(description)-1]
		}
		description += "…"
	}
	return description, p.Current.Track.Cover
}

func playbackMetadata(base string, p Playback, settings PlaybackSettings) (name, description, cover string) {
	name = base
	if !settings.HideNicknameStatus {
		name = songNickname(base, p)
	}
	if !settings.HideDescription {
		description, _ = songMetadata(p)
	}
	if !settings.HideAvatar && p.Current != nil {
		cover = p.Current.Track.Cover
	}
	return
}

// A buffered event coalesces state changes without polling or blocking playback.
func (r *botRun) wakeMetadataLocked() {
	select {
	case r.metadataWake <- struct{}{}:
	default:
	}
}

func (r *botRun) metadataLoop(ctx context.Context, media *Media, c *ts.Client, address string) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = strings.Trim(address, "[]")
	}
	r.mu.Lock()
	r.metadataWake = make(chan struct{}, 1)
	wake := r.metadataWake
	r.wakeMetadataLocked()
	r.mu.Unlock()
	lastDescription, lastCover := "\x00", "\x00"
	lastName := ""
	var descriptionError, coverError, nicknameError error
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		r.mu.Lock()
		name, description, cover := playbackMetadata(r.config.Name, r.playback, r.config.PlaybackSettings)
		coverProvider := ""
		if r.playback.Current != nil {
			coverProvider = r.playback.Current.Track.Reference.Provider
		}
		r.mu.Unlock()
		if name != lastName {
			nicknameError = r.setNickname(c, name)
			if nicknameError == nil {
				lastName = name
			}
		}
		if name == lastName {
			nicknameError = nil
		}
		if description == lastDescription {
			descriptionError = nil
		}
		if cover == lastCover {
			coverError = nil
		}
		if description == lastDescription && cover == lastCover && name == lastName {
			r.mu.Lock()
			r.status.MetadataError = ""
			r.mu.Unlock()
			continue
		}
		work, cancel := context.WithTimeout(ctx, 20*time.Second)
		err = nil
		if description != lastDescription {
			err = c.ExecCommand(commands.BuildCommand("clientedit", map[string]string{"clid": strconv.Itoa(int(c.ClientID())), "client_description": description}), 5*time.Second)
			descriptionError = err
			if err == nil {
				lastDescription = description
			}
		}
		if cover != lastCover && cover == "" {
			coverError = c.ExecCommand(commands.BuildCommand("clientupdate", map[string]string{"client_flag_avatar": ""}), 5*time.Second)
			if coverError == nil {
				lastCover = cover
			}
		}
		if cover != lastCover && cover != "" {
			var avatar []byte
			avatar, err = media.coverAvatar(work, cover, coverProvider)
			r.mu.Lock()
			_, _, currentCover := playbackMetadata(r.config.Name, r.playback, r.config.PlaybackSettings)
			r.mu.Unlock()
			if work.Err() == nil && currentCover == cover && err == nil {
				var info *ts.FileUploadInfo
				info, err = c.FileTransferInitUpload(0, "/avatar", "", uint64(len(avatar)), true)
				if err == nil {
					err = ts.UploadFileDataContext(work, host, info, bytes.NewReader(avatar))
				}
				if err == nil && work.Err() == nil {
					err = c.ExecCommand(commands.BuildCommand("clientupdate", map[string]string{"client_flag_avatar": fmt.Sprintf("%x", md5.Sum(avatar))}), 5*time.Second)
					if err == nil {
						lastCover = cover
					}
				}
			}
			coverError = err
		}
		cancel()
		r.mu.Lock()
		if descriptionError != nil || coverError != nil || nicknameError != nil {
			// Avoid retaining signed image URLs. Failed updates retry on the next state event.
			var messages []string
			if nicknameError != nil {
				messages = append(messages, "昵称："+nicknameError.Error())
			}
			if descriptionError != nil {
				messages = append(messages, "歌名："+descriptionError.Error())
			}
			if coverError != nil {
				var u *url.Error
				if errors.As(coverError, &u) {
					coverError = u.Err
				}
				messages = append(messages, "封面："+coverError.Error())
			}
			r.status.MetadataError = strings.Join(messages, "；")
		} else {
			r.status.MetadataError = ""
		}
		r.mu.Unlock()
	}
}

func coverCDN(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "i.scdn.co", "mosaic.scdn.co", "i.ytimg.com", "i1.sndcdn.com":
		return true
	}
	return false
}

func (m *Media) coverAvatar(ctx context.Context, raw, provider string) ([]byte, error) {
	select {
	case m.covers <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-m.covers }()
	var data []byte
	if raw != "" {
		u, err := url.Parse(raw)
		if err != nil || !httpURL(raw) || u.User != nil {
			return nil, errors.New("封面地址无效")
		}
		client := m.client
		if coverCDN(u) {
			copyClient := *m.foreignClient
			copyClient.CheckRedirect = func(r *http.Request, via []*http.Request) error {
				if len(via) >= 5 || !coverCDN(r.URL) {
					return errors.New("封面重定向无效")
				}
				return nil
			}
			client = &copyClient
		} else if domesticProviderName(provider) {
			route, err := m.Catalog().domesticRoute(ctx)
			if err != nil {
				return nil, err
			}
			if route.proxy != "" {
				copyClient := *m.client
				copyClient.Transport = route.transport
				client = &copyClient
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, err
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, errors.New("封面下载失败")
		}
		data, err = io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
		if err != nil {
			return nil, err
		}
		if len(data) > 4<<20 {
			return nil, errors.New("封面文件过大")
		}
	}
	return avatarImage(data)
}

func avatarImage(data []byte) ([]byte, error) {
	var src image.Image
	if len(data) > 0 {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 4_000_000 {
			return nil, errors.New("封面像素过多")
		}
		src, _, err = image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
	} else {
		src = image.NewUniform(color.RGBA{R: 38, G: 52, B: 66, A: 255})
	}
	// ponytail: native avatars need only a small thumbnail; no full-size image cache.
	dst := image.NewRGBA(image.Rect(0, 0, 192, 192))
	b := src.Bounds()
	if len(data) == 0 {
		b = dst.Bounds()
	}
	side := min(b.Dx(), b.Dy())
	x0, y0 := b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2
	for y := 0; y < 192; y++ {
		for x := 0; x < 192; x++ {
			dst.Set(x, y, src.At(x0+x*side/192, y0+y*side/192))
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, dst, &jpeg.Options{Quality: 75}); err != nil {
		return nil, err
	}
	if encoded.Len() > 64<<10 {
		return nil, errors.New("头像超过服务器默认大小限制")
	}
	return encoded.Bytes(), nil
}

func songNickname(base string, p Playback) string {
	suffix := "待机"
	if p.Current != nil {
		suffix = p.Current.Track.Title
		if len(p.Current.Track.Artists) > 0 {
			suffix += "-" + strings.Join(p.Current.Track.Artists, " / ")
		}
	}
	clean := func(s string) []rune {
		return []rune(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, s))
	}
	name, song := clean(base), clean(suffix)
	// TeamSpeak nicknames have a 30-character ceiling; reserve room for status.
	if len(name) > 24 {
		name = append(name[:23], '…')
	}
	room := 30 - len(name) - 2
	if len(song) > room {
		song = append(song[:room-1], '…')
	}
	return string(name) + "[" + string(song) + "]"
}

// Serialize manual renames and playback updates. TeamSpeak may reject setting
// even our own current nickname with 513; another client's conflict stays an error.
func (r *botRun) setNickname(c *ts.Client, name string) error {
	r.nicknameMu.Lock()
	defer r.nicknameMu.Unlock()
	info, err := c.GetClientInfo(c.ClientID())
	if err != nil {
		return err
	}
	if info["client_nickname"] == name {
		return nil
	}
	return c.ExecCommand(commands.BuildCommand("clientupdate", map[string]string{"client_nickname": name}), 5*time.Second)
}
