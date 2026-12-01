package music

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var domesticTransport = &http.Transport{DialContext: publicAudioDial, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second, MaxIdleConns: 4, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}

type biliVideo struct {
	BVID     string `json:"bvid"`
	Title    string `json:"title"`
	Pic      string `json:"pic"`
	Duration int64  `json:"duration"`
	Owner    struct {
		Name string `json:"name"`
	} `json:"owner"`
	Pages []struct {
		CID      int64  `json:"cid"`
		Page     int    `json:"page"`
		Part     string `json:"part"`
		Duration int64  `json:"duration"`
	} `json:"pages"`
}

func biliParts(id string) (string, int) {
	parts := strings.Split(id, ":")
	p := 1
	if len(parts) == 2 {
		p, _ = strconv.Atoi(parts[1])
	}
	return parts[0], p
}
func (c *Catalog) readBilibili(ctx context.Context, ref Reference) (Collection, error) {
	out := Collection{Reference: ref, Tracks: []Track{}}
	if strings.HasPrefix(ref.ID, "season:") || strings.HasPrefix(ref.ID, "series:") {
		parts := strings.Split(ref.ID, ":")
		endpoint := "/x/polymer/web-space/seasons_archives_list"
		for page := 1; ; page++ {
			q := url.Values{"mid": {parts[1]}, "season_id": {parts[2]}, "page_num": {strconv.Itoa(page)}, "page_size": {"30"}}
			if parts[0] == "series" {
				endpoint = "/x/series/archives"
				q = url.Values{"mid": {parts[1]}, "series_id": {parts[2]}, "pn": {strconv.Itoa(page)}, "ps": {"30"}}
			}
			var data struct {
				Page struct {
					Total int `json:"total"`
				} `json:"page"`
				Meta struct {
					Name string `json:"name"`
				} `json:"meta"`
				Archives []biliVideo `json:"archives"`
			}
			if err := c.biliJSON(ctx, endpoint, q, &data); err != nil {
				return out, err
			}
			if data.Page.Total > 2000 {
				return out, SourceError("B站合集超过 2000 条，请拆分点播")
			}
			if page == 1 {
				out.Total = data.Page.Total
				out.Title = data.Meta.Name
				if out.Title == "" {
					out.Title = "B站公开合集 " + parts[2]
				}
			}
			for _, v := range data.Archives {
				r, err := validateReference(Reference{Provider: "bilibili", Kind: "track", ID: v.BVID}, "", "")
				if err != nil {
					return out, err
				}
				out.Tracks = append(out.Tracks, Track{Reference: r, Title: v.Title, Cover: v.Pic})
			}
			if len(out.Tracks) >= out.Total {
				break
			}
			if len(data.Archives) == 0 || page >= 67 {
				return out, SourceError("B站未返回完整合集，未加入队列")
			}
		}
	} else {
		bv, p := biliParts(ref.ID)
		var v biliVideo
		if err := c.biliJSON(ctx, "/x/web-interface/view", url.Values{"bvid": {bv}}, &v); err != nil {
			return out, err
		}
		out.Title = v.Title
		if len(v.Pages) > 2000 {
			return out, SourceError("视频分 P 超过 2000 条")
		}
		for _, part := range v.Pages {
			if ref.Kind == "track" && part.Page != p {
				continue
			}
			title := v.Title
			if len(v.Pages) > 1 {
				title += fmt.Sprintf(" · P%d %s", part.Page, part.Part)
			}
			id := bv
			if part.Page > 1 {
				id += ":" + strconv.Itoa(part.Page)
			}
			out.Tracks = append(out.Tracks, Track{Reference: Reference{Provider: "bilibili", Kind: "track", ID: id}, Title: title, Artists: []string{v.Owner.Name}, Cover: v.Pic, DurationMS: part.Duration * 1000})
		}
		out.Total = len(out.Tracks)
	}
	if len(out.Tracks) == 0 || len(out.Tracks) != out.Total {
		return out, SourceError("未找到完整的公开视频或合集")
	}
	out.Complete = true
	return out, nil
}
func (c *Catalog) audioBilibili(ctx context.Context, ref Reference) ([]AudioSource, error) {
	ctx, route, err := c.pinDomesticRoute(ctx)
	if err != nil {
		return nil, err
	}
	bv, p := biliParts(ref.ID)
	var v biliVideo
	if err := c.biliJSON(ctx, "/x/web-interface/view", url.Values{"bvid": {bv}}, &v); err != nil {
		return nil, err
	}
	var cid int64
	for _, part := range v.Pages {
		if part.Page == p {
			cid = part.CID
		}
	}
	if cid == 0 {
		return nil, SourceError("B站视频分 P 不存在")
	}
	var data struct {
		Dash struct {
			Audio []struct {
				BaseURL   string   `json:"baseUrl"`
				BackupURL []string `json:"backupUrl"`
			} `json:"audio"`
		} `json:"dash"`
	}
	if err := c.biliJSON(ctx, "/x/player/wbi/playurl", url.Values{"bvid": {bv}, "cid": {strconv.FormatInt(cid, 10)}, "fnval": {"16"}, "qn": {"64"}}, &data); err != nil {
		return nil, err
	}
	out := []AudioSource{}
	for _, a := range data.Dash.Audio {
		for _, u := range append([]string{a.BaseURL}, a.BackupURL...) {
			if httpURL(u) {
				out = append(out, AudioSource{Provider: "bilibili", URL: u, Headers: map[string]string{"Referer": "https://www.bilibili.com/", "User-Agent": "Mozilla/5.0"}, domestic: route})
			}
		}
	}
	if len(out) == 0 {
		return nil, SourceError("B站未返回公开完整音轨，可能需要登录或会员权限")
	}
	return out, nil
}
