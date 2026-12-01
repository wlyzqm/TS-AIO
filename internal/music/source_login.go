package music

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/AynaLivePlayer/miaosic"
	"github.com/AynaLivePlayer/miaosic/providers/kugou"
	"github.com/AynaLivePlayer/miaosic/providers/qq"
	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

var LoginProviders = []string{"bilibili", "qq", "kugou"}

// A pending login has its own adapter: scanning never changes playback credentials
// until the caller has persisted the confirmed session successfully.
type SourceLogin struct {
	provider string
	qr       *miaosic.QrLoginSession
	api      domesticAPI
	bili     *http.Client
	session  string
}

func (c *Catalog) RestoreSourceSession(ctx context.Context, provider, raw string) error {
	if provider == "bilibili" {
		return c.restoreBili(raw)
	}
	return c.use(ctx, provider, func(p domesticAPI) error {
		login, ok := p.(miaosic.Loginable)
		if !ok {
			return SourceError("该音源暂不支持登录")
		}
		if raw == "" {
			return login.Logout()
		}
		return login.RestoreSession(raw)
	})
}

func StartSourceLogin(ctx context.Context, provider string) (*SourceLogin, string, error) {
	return startSourceLogin(ctx, provider, nil)
}

func (c *Catalog) StartSourceLogin(ctx context.Context, provider string) (*SourceLogin, string, error) {
	ctx, route, err := c.pinDomesticRoute(ctx)
	if err != nil {
		return nil, "", err
	}
	return startSourceLogin(ctx, provider, route.transport)
}

func startSourceLogin(ctx context.Context, provider string, transport http.RoundTripper) (*SourceLogin, string, error) {
	f := &SourceLogin{provider: provider}
	var err error
	switch provider {
	case "bilibili":
		f.bili = newBiliClient()
		if transport != nil {
			f.bili.Transport = transport
		}
		var data struct {
			URL string `json:"url"`
			Key string `json:"qrcode_key"`
		}
		code, e := biliRequest(ctx, f.bili, biliPassport+"generate", nil, &data)
		if e != nil {
			return nil, "", e
		}
		if code != 0 {
			return nil, "", SourceError("B站暂时无法生成二维码")
		}
		f.qr = &miaosic.QrLoginSession{Url: data.URL, Key: data.Key}
	case "qq":
		f.api = qq.NewQQMusicProvider("qq")
	case "kugou":
		f.api = kugou.NewKugou(false)
	default:
		return nil, "", SourceError("该音源暂不支持扫码登录")
	}
	if f.api != nil {
		if transport != nil {
			if p, ok := f.api.(interface{ SetTransport(http.RoundTripper) }); ok {
				p.SetTransport(transport)
			}
		}
		f.api.SetContext(ctx)
		f.qr, err = f.api.(miaosic.Loginable).QrLogin()
		f.api.SetContext(context.Background())
		if err != nil {
			return nil, "", SourceError("平台二维码生成失败，请稍后重试")
		}
	}
	if f.qr == nil || f.qr.Key == "" || !httpURL(f.qr.Url) || len(f.qr.Url) > 4096 {
		return nil, "", SourceError("平台未返回有效二维码")
	}
	matrix, err := qrcode.NewQRCodeWriter().Encode(f.qr.Url, gozxing.BarcodeFormat_QR_CODE, 256, 256, nil)
	if err != nil {
		return nil, "", SourceError("二维码生成失败")
	}
	var image bytes.Buffer
	if err = png.Encode(&image, matrix); err != nil {
		return nil, "", err
	}
	return f, "data:image/png;base64," + base64.StdEncoding.EncodeToString(image.Bytes()), nil
}

func (f *SourceLogin) Poll(ctx context.Context) (status, session string, err error) {
	if f.session != "" {
		return "confirmed", f.session, nil
	}
	if f.bili != nil {
		var data struct {
			Code *int `json:"code"`
		}
		code, e := biliRequest(ctx, f.bili, biliPassport+"poll", url.Values{"qrcode_key": {f.qr.Key}}, &data)
		if e != nil {
			return "", "", e
		}
		if code != 0 {
			return "", "", SourceError("B站二维码查询失败")
		}
		if data.Code == nil {
			return "", "", SourceError("B站二维码状态不完整")
		}
		switch *data.Code {
		case 86101:
			return "waiting", "", nil
		case 86090:
			return "scanned", "", nil
		case 86038:
			return "expired", "", nil
		case 0:
			var nav struct {
				IsLogin bool `json:"isLogin"`
			}
			code, e = biliRequest(ctx, f.bili, biliAPI+"/x/web-interface/nav", nil, &nav)
			if e != nil {
				return "", "", e
			}
			if code != 0 || !nav.IsLogin {
				return "", "", SourceError("B站未确认有效登录，请重新扫码")
			}
			u, _ := url.Parse(biliAPI)
			cookies := f.bili.Jar.Cookies(u)
			valid := false
			for _, cookie := range cookies {
				if cookie.Name == "SESSDATA" && cookie.Value != "" {
					valid = true
				}
			}
			if !valid {
				return "", "", SourceError("B站未返回登录凭据，请重新扫码")
			}
			raw, _ := json.Marshal(cookies)
			f.session = string(raw)
		default:
			return "failed", "", nil
		}
	} else {
		f.api.SetContext(ctx)
		defer f.api.SetContext(context.Background())
		p := f.api.(miaosic.Loginable)
		result, e := p.QrLoginVerify(f.qr)
		if e != nil || result == nil {
			return "", "", SourceError("平台二维码状态查询失败，请重试")
		}
		if !result.Success {
			if result.Status == "failed" {
				return "failed", "", SourceError(result.Message)
			}
			if result.Status != "" {
				return result.Status, "", nil
			}
			if strings.Contains(result.Message, "过期") || strings.Contains(result.Message, "失效") {
				return "expired", "", nil
			}
			if strings.Contains(result.Message, "拒绝") {
				return "failed", "", nil
			}
			if strings.Contains(result.Message, "确认") {
				return "scanned", "", nil
			}
			return "waiting", "", nil
		}
		f.session = p.SaveSession()
	}
	return "confirmed", f.session, nil
}

// Covers never use account cookies; restrict the destination before the public-IP dial.
func FetchBiliCover(ctx context.Context, raw string) ([]byte, string, error) {
	return fetchBiliCover(ctx, raw, nil)
}

func (c *Catalog) FetchBiliCover(ctx context.Context, raw string) ([]byte, string, error) {
	ctx, route, err := c.pinDomesticRoute(ctx)
	if err != nil {
		return nil, "", err
	}
	return fetchBiliCover(ctx, raw, route.transport)
}

func fetchBiliCover(ctx context.Context, raw string, transport http.RoundTripper) ([]byte, string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".hdslb.com") || u.Port() != "" || u.User != nil || !strings.HasPrefix(u.Path, "/bfs/") || len(raw) > 2048 {
		return nil, "", SourceError("无效的B站封面地址")
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	req.Header.Set("Referer", biliOrigin)
	req.Header.Set("User-Agent", biliUserAgent)
	client := newBiliClient()
	if transport != nil {
		client.Transport = transport
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, "", SourceError("封面暂不可用")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, "", SourceError("封面暂不可用")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return nil, "", SourceError("封面读取失败")
	}
	kind := http.DetectContentType(data)
	if kind != "image/jpeg" && kind != "image/png" && kind != "image/webp" && kind != "image/gif" {
		return nil, "", SourceError("封面格式不支持")
	}
	return data, kind, nil
}
