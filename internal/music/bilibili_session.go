package music

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

const biliOrigin = "https://www.bilibili.com/"
const biliAPI = "https://api.bilibili.com"
const biliPassport = "https://passport.bilibili.com/x/passport-login/web/qrcode/"
const biliUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

type biliSession struct {
	mu                                 sync.Mutex
	client                             *http.Client
	mixin                              string
	keyUntil, cooldown, bootstrapAfter time.Time
}

func newBiliClient() *http.Client {
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	return &http.Client{Timeout: 20 * time.Second, Transport: domesticTransport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func biliRequest(ctx context.Context, client *http.Client, endpoint string, params url.Values, target any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", biliUserAgent)
	req.Header.Set("Referer", biliOrigin)
	req.Header.Set("Origin", strings.TrimSuffix(biliOrigin, "/"))
	req.Header.Set("Accept", "application/json, text/plain, */*")
	res, err := client.Do(req)
	if err != nil {
		return 0, SourceError("B站网络请求失败，请稍后重试")
	}
	defer res.Body.Close()
	if res.StatusCode == 412 || res.StatusCode == 429 {
		return -352, nil
	}
	var reply struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&reply) != nil {
		return 0, SourceError("B站接口暂不可用")
	}
	if reply.Code == nil {
		return 0, SourceError("B站返回数据不完整")
	}
	if target != nil && len(reply.Data) > 0 && string(reply.Data) != "null" {
		if err := json.Unmarshal(reply.Data, target); err != nil {
			return *reply.Code, SourceError("B站返回数据不完整")
		}
	}
	return *reply.Code, nil
}

// The web client signs sorted, percent-encoded parameters with the nav image key.
func biliSign(params url.Values, key string, now time.Time) url.Values {
	q := url.Values{}
	for k, values := range params {
		for _, value := range values {
			q.Add(k, strings.Map(func(r rune) rune {
				if strings.ContainsRune("!'()*", r) {
					return -1
				}
				return r
			}, value))
		}
	}
	q.Set("wts", strconv.FormatInt(now.Unix(), 10))
	sum := md5.Sum([]byte(strings.ReplaceAll(q.Encode(), "+", "%20") + key))
	q.Set("w_rid", hex.EncodeToString(sum[:]))
	return q
}

func (c *Catalog) biliJSON(ctx context.Context, endpoint string, params url.Values, target any) error {
	var err error
	ctx, _, err = c.pinDomesticRoute(ctx)
	if err != nil {
		return err
	}
	s := &c.bili
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if time.Now().Before(s.cooldown) {
		return SourceError("B站风控冷却中，请一分钟后重试；管理员可在「音源账号」扫码登录")
	}
	if s.client == nil {
		s.client = newBiliClient()
		s.client.Transport = catalogDomesticTransport{catalog: c}
	}
	if time.Now().After(s.bootstrapAfter) {
		s.bootstrapAfter = time.Now().Add(time.Hour)
		var data struct {
			B3 string `json:"b_3"`
			B4 string `json:"b_4"`
		}
		code, err := biliRequest(ctx, s.client, biliAPI+"/x/frontend/finger/spi", nil, &data)
		if err == nil && code == 0 && data.B3 != "" {
			u, _ := url.Parse(biliOrigin)
			s.client.Jar.SetCookies(u, []*http.Cookie{{Name: "buvid3", Value: data.B3, Domain: ".bilibili.com", Path: "/"}, {Name: "buvid4", Value: data.B4, Domain: ".bilibili.com", Path: "/"}})
		}
	}
	if strings.Contains(endpoint, "/wbi/") {
		if time.Now().After(s.keyUntil) {
			var nav struct {
				WBI struct {
					Img string `json:"img_url"`
					Sub string `json:"sub_url"`
				} `json:"wbi_img"`
			}
			code, err := biliRequest(ctx, s.client, biliAPI+"/x/web-interface/nav", nil, &nav)
			if err != nil {
				return err
			}
			if code != 0 && code != -101 {
				return s.failure(code)
			}
			key := strings.Split(path.Base(nav.WBI.Img), ".")[0] + strings.Split(path.Base(nav.WBI.Sub), ".")[0]
			if len(key) != 64 {
				return SourceError("B站签名信息暂不可用，请稍后重试")
			}
			order := []int{46, 47, 18, 2, 53, 8, 23, 32, 15, 50, 10, 31, 58, 3, 45, 35, 27, 43, 5, 49, 33, 9, 42, 19, 29, 28, 14, 39, 12, 38, 41, 13}
			mixin := make([]byte, 32)
			for i, j := range order {
				mixin[i] = key[j]
			}
			s.mixin, s.keyUntil = string(mixin), time.Now().Add(10*time.Minute)
		}
		params = biliSign(params, s.mixin, time.Now())
	}
	code, err := biliRequest(ctx, s.client, biliAPI+endpoint, params, target)
	if err != nil {
		return err
	}
	if code != 0 {
		return s.failure(code)
	}
	return nil
}

func (s *biliSession) failure(code int) error {
	if code == -352 || code == -412 || code == -799 {
		s.cooldown = time.Now().Add(time.Minute)
		s.keyUntil = time.Time{}
		return SourceError("B站触发风控（" + strconv.Itoa(code) + "），已暂停请求一分钟；请在「音源账号」扫码登录后重试")
	}
	if code == -101 {
		return SourceError("B站登录已失效，请在「音源账号」重新扫码")
	}
	return SourceError(fmt.Sprintf("B站拒绝读取（%d），请检查内容权限", code))
}

func (c *Catalog) restoreBili(raw string) error {
	var cookies []*http.Cookie
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &cookies); err != nil {
			return err
		}
	}
	c.bili.mu.Lock()
	defer c.bili.mu.Unlock()
	client := newBiliClient()
	client.Transport = catalogDomesticTransport{catalog: c}
	u, _ := url.Parse(biliAPI)
	client.Jar.SetCookies(u, cookies)
	c.bili.client = client
	c.bili.keyUntil, c.bili.cooldown, c.bili.bootstrapAfter = time.Time{}, time.Time{}, time.Time{}
	return nil
}
