package music

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

type Reference struct {
	Provider string `json:"provider"`
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	URL      string `json:"url,omitempty"`
}

var decimalID = regexp.MustCompile(`^[0-9]+$`)
var alphaID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var kugouCollection = regexp.MustCompile(`^(gcid_[A-Za-z0-9]+|collection_[0-9]+_[0-9]+_[0-9]+_[0-9]+)$`)
var providers = map[string]string{"qq": "QQ 音乐", "kuwo": "酷我音乐", "kugou": "酷狗音乐", "spotify": "Spotify", "youtube": "YouTube", "youtube_music": "YouTube Music", "soundcloud": "SoundCloud", "bilibili": "B站", "bandcamp": "Bandcamp", "radio": "广播电台"}

// Identify recognizes only platform-owned URLs. Numeric IDs need an explicit
// provider and kind; selecting the first platform that accepts digits is unsafe.
func Identify(input, provider, kind string) (Reference, error) {
	input = strings.TrimSpace(input)
	if len(input) > 4096 || input == "" {
		return Reference{}, errors.New("请输入歌曲或歌单链接")
	}
	if kind != "" && kind != "track" && kind != "playlist" {
		return Reference{}, errors.New("内容类型应为 track 或 playlist")
	}
	if strings.HasPrefix(input, "spotify:") {
		parts := strings.Split(input, ":")
		if len(parts) != 3 {
			return Reference{}, errors.New("无效的 Spotify 链接")
		}
		return validateReference(Reference{Provider: "spotify", Kind: parts[1], ID: parts[2]}, provider, kind)
	}
	if strings.HasPrefix(input, "BV") && !strings.Contains(input, "/") {
		if provider == "" {
			provider = "bilibili"
		}
		if kind == "" {
			kind = "track"
		}
		return validateReference(Reference{Provider: "bilibili", Kind: kind, ID: input}, provider, kind)
	}
	if provider == "bilibili" && (strings.HasPrefix(input, "season:") || strings.HasPrefix(input, "series:")) {
		return validateReference(Reference{Provider: provider, Kind: "playlist", ID: input}, provider, kind)
	}
	u, err := url.Parse(input)
	if err != nil {
		return Reference{}, errors.New("链接格式不正确")
	}
	if u.Scheme == "" && u.Host == "" {
		if strings.HasPrefix(input, "BV") {
			if provider == "" {
				provider = "bilibili"
			}
			if kind == "" {
				kind = "track"
			}
		}
		if provider == "" || kind == "" {
			return Reference{}, errors.New("使用原始 ID 时请选择平台及歌曲/歌单类型")
		}
		return validateReference(Reference{Provider: provider, Kind: kind, ID: input}, provider, kind)
	}
	if u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.Port() != "" {
		return Reference{}, errors.New("仅接受音乐平台的 HTTP(S) 分享链接")
	}
	host := strings.ToLower(u.Hostname())
	path := strings.Trim(u.Path, "/")
	q := u.Query()
	ref := Reference{Kind: "track", URL: input}
	if strings.HasPrefix(u.Fragment, "hash=") {
		q, _ = url.ParseQuery(u.Fragment)
	}
	if strings.HasPrefix(u.Fragment, "/") {
		fragment, e := url.Parse(u.Fragment)
		if e == nil {
			path = strings.Trim(fragment.Path, "/")
			q = fragment.Query()
		}
	}
	parts := strings.Split(path, "/")
	switch {
	case host == "www.bilibili.com" || host == "bilibili.com":
		ref.Provider = "bilibili"
		if len(parts) == 2 && parts[0] == "video" {
			ref.ID = parts[1]
			if kind == "playlist" {
				ref.Kind = "playlist"
			} else if p := q.Get("p"); p != "" && p != "1" {
				ref.ID += ":" + p
			}
		}
	case host == "space.bilibili.com":
		ref.Provider = "bilibili"
		ref.Kind = "playlist"
		typ := "season"
		sid := q.Get("sid")
		if q.Get("type") == "series" || strings.Contains(path, "seriesdetail") {
			typ = "series"
		}
		if len(parts) == 3 && parts[1] == "lists" {
			sid = parts[2]
		} else if len(parts) != 3 || parts[1] != "channel" || (parts[2] != "collectiondetail" && parts[2] != "seriesdetail") {
			return Reference{}, errors.New("请输入B站公开合集的完整链接")
		}
		ref.ID = typ + ":" + parts[0] + ":" + sid
	case strings.HasSuffix(host, ".bandcamp.com"):
		ref.Provider = "bandcamp"
		ref.ID = host + "/" + path
		if len(parts) == 2 && parts[0] == "album" {
			ref.Kind = "playlist"
		}
	default:
		switch host {
		case "y.qq.com", "i.y.qq.com":
			ref.Provider = "qq"
			for i, v := range parts {
				if (v == "songDetail" || v == "song") && i+1 < len(parts) {
					ref.ID = parts[i+1]
				}
				if v == "playlist" && i+1 < len(parts) {
					ref.Kind = "playlist"
					ref.ID = parts[i+1]
				}
			}
			if ref.ID == "" {
				ref.ID = q.Get("songmid")
			}
			if ref.ID == "" && q.Get("disstid") != "" {
				ref.Kind = "playlist"
				ref.ID = q.Get("disstid")
			}
		case "www.kuwo.cn", "kuwo.cn", "m.kuwo.cn":
			ref.Provider = "kuwo"
			for i, v := range parts {
				if (v == "play_detail" || v == "play") && i+1 < len(parts) {
					ref.ID = parts[i+1]
				}
				if (v == "playlist_detail" || v == "playlist") && i+1 < len(parts) {
					ref.Kind = "playlist"
					ref.ID = parts[i+1]
				}
			}
			if ref.ID == "" {
				ref.ID = q.Get("rid")
			}
			if ref.ID == "" && q.Get("pid") != "" {
				ref.Kind = "playlist"
				ref.ID = q.Get("pid")
			}
		case "www.kugou.com", "kugou.com", "m.kugou.com", "www2.kugou.com":
			ref.Provider = "kugou"
			ref.ID = q.Get("hash")
			if ref.ID == "" {
				for _, key := range []string{"global_collection_id", "gcid"} {
					if q.Get(key) != "" {
						ref.Kind = "playlist"
						ref.ID = q.Get(key)
						if key == "gcid" && !strings.HasPrefix(ref.ID, "gcid_") {
							ref.ID = "gcid_" + ref.ID
						}
						break
					}
				}
			}
			if ref.ID == "" {
				for _, v := range parts {
					if kugouCollection.MatchString(v) {
						ref.Kind = "playlist"
						ref.ID = v
						break
					}
				}
			}
		case "open.spotify.com":
			ref.Provider = "spotify"
			if len(parts) > 0 && strings.HasPrefix(parts[0], "intl-") {
				parts = parts[1:]
			}
			if len(parts) == 2 {
				ref.Kind = parts[0]
				ref.ID = parts[1]
			}
		case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com", "youtu.be":
			ref.Provider = "youtube"
			if host == "music.youtube.com" {
				ref.Provider = "youtube_music"
			}
			ref.ID = q.Get("v")
			if host == "youtu.be" {
				ref.ID = parts[0]
			}
			if len(parts) == 2 && (parts[0] == "shorts" || parts[0] == "embed" || parts[0] == "live") {
				ref.ID = parts[1]
			}
			if q.Get("list") != "" && (ref.ID == "" || kind == "playlist") {
				ref.Kind = "playlist"
				ref.ID = q.Get("list")
			}
		case "soundcloud.com", "www.soundcloud.com", "m.soundcloud.com":
			ref.Provider = "soundcloud"
			if len(parts) == 3 && parts[1] == "sets" {
				ref.Kind = "playlist"
			} else if len(parts) != 2 {
				return Reference{}, errors.New("此 SoundCloud 链接不是歌曲或歌单")
			}
			ref.ID = path
		default:
			return Reference{}, errors.New("未识别的平台链接；请使用平台歌曲或歌单的完整分享地址")
		}
	}
	return validateReference(ref, provider, kind)
}
func validateReference(ref Reference, provider, kind string) (Reference, error) {
	if providers[ref.Provider] == "" || ref.Kind != "track" && ref.Kind != "playlist" || len(ref.ID) > 512 || ref.ID == "" {
		return Reference{}, errors.New("无法从链接读取歌曲或歌单 ID")
	}
	if provider != "" && provider != ref.Provider {
		return Reference{}, errors.New("链接平台与所选平台不一致")
	}
	if kind != "" && kind != ref.Kind {
		return Reference{}, errors.New("链接类型与所选类型不一致")
	}
	valid := false
	switch ref.Provider {
	case "bilibili":
		valid = regexp.MustCompile(`^BV[1-9A-HJ-NP-Za-km-z]{10}(:[1-9][0-9]{0,3})?$`).MatchString(ref.ID)
		if ref.Kind == "playlist" {
			valid = regexp.MustCompile(`^(BV[1-9A-HJ-NP-Za-km-z]{10}|(season|series):[1-9][0-9]*:[1-9][0-9]*)$`).MatchString(ref.ID)
		}
	case "bandcamp":
		valid = regexp.MustCompile(`^[a-z0-9-]+\.bandcamp\.com/(track|album)/[A-Za-z0-9_-]+$`).MatchString(ref.ID) && ((ref.Kind == "track" && strings.Contains(ref.ID, "/track/")) || (ref.Kind == "playlist" && strings.Contains(ref.ID, "/album/")))
	case "radio":
		valid = ref.Kind == "track" && regexp.MustCompile(`^[a-z0-9-]{1,64}$`).MatchString(ref.ID)
	case "kuwo":
		valid = decimalID.MatchString(ref.ID)
	case "qq":
		valid = ref.Kind == "playlist" && decimalID.MatchString(ref.ID) || ref.Kind == "track" && len(ref.ID) == 14 && alphaID.MatchString(ref.ID)
	case "kugou":
		valid = ref.Kind == "playlist" && kugouCollection.MatchString(ref.ID) || ref.Kind == "track" && regexp.MustCompile(`^[a-fA-F0-9]{32}$`).MatchString(ref.ID)
	case "spotify":
		valid = len(ref.ID) == 22 && regexp.MustCompile(`^[A-Za-z0-9]+$`).MatchString(ref.ID)
	case "youtube", "youtube_music":
		valid = alphaID.MatchString(ref.ID) && (ref.Kind == "playlist" || len(ref.ID) == 11)
	case "soundcloud":
		parts := strings.Split(ref.ID, "/")
		valid = ref.Kind == "track" && len(parts) == 2 || ref.Kind == "playlist" && len(parts) == 3 && parts[1] == "sets"
		for _, part := range parts {
			valid = valid && alphaID.MatchString(part)
		}
	}
	if !valid {
		return Reference{}, errors.New("音乐 ID 格式不正确")
	}
	return ref, nil
}
