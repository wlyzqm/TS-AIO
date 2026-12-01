package music

import (
	"context"
	"encoding/json"
	"github.com/AynaLivePlayer/miaosic"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

type sourceRoundTrip func(*http.Request) (*http.Response, error)

func (f sourceRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func sourceReply(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestBiliSessionSigningAndCooldown(t *testing.T) {
	c := NewCatalog()
	client := newBiliClient()
	c.bili.client = client
	calls := 0
	client.Transport = sourceRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Referer") != biliOrigin || r.Header.Get("User-Agent") != biliUserAgent {
			t.Fatal("missing browser headers")
		}
		switch r.URL.Path {
		case "/x/frontend/finger/spi":
			return sourceReply(`{"code":0,"data":{"b_3":"device3","b_4":"device4"}}`), nil
		case "/x/web-interface/nav":
			return sourceReply(`{"code":-101,"data":{"wbi_img":{"img_url":"https://i0.hdslb.com/bfs/wbi/7cd084941338484aae1ad9425b84077c.png","sub_url":"https://i0.hdslb.com/bfs/wbi/4932caff0ff746eab6f01bf08b70ac45.png"}}}`), nil
		default:
			if len(r.URL.Query().Get("w_rid")) != 32 || r.URL.Query().Get("wts") == "" {
				t.Fatal("missing WBI signature")
			}
			if cookie, e := r.Cookie("buvid3"); e != nil || cookie.Value != "device3" {
				t.Fatal("session not reused")
			}
			return sourceReply(`{"code":-352,"data":null}`), nil
		}
	})
	var data any
	err := c.biliJSON(context.Background(), "/x/player/wbi/playurl", url.Values{"bvid": {"BV123"}}, &data)
	if err == nil || !strings.Contains(err.Error(), "352") {
		t.Fatal(err)
	}
	if err = c.biliJSON(context.Background(), "/x/player/wbi/playurl", nil, &data); err == nil || calls != 3 {
		t.Fatal("risk control must not trigger a retry storm", calls, err)
	}
	if c.bili.mixin != "ea1db124af3c7062474693fa704f4ff8" {
		t.Fatal("incorrect WBI mixin", c.bili.mixin)
	}
	q := biliSign(url.Values{"x": {"a b!'()*"}}, "key", time.Unix(123, 0))
	if q.Get("x") != "a b" || q.Get("wts") != "123" || q.Get("w_rid") != "a53103cc55bc8dd95f75a009602e8127" {
		t.Fatal("incorrect WBI canonicalization", q)
	}
	if err = c.restoreBili(`[{"Name":"SESSDATA","Value":"test-session"}]`); err != nil {
		t.Fatal(err)
	}
	if !c.bili.cooldown.IsZero() {
		t.Fatal("login must reset cooldown")
	}
	u, _ := url.Parse(biliAPI)
	if !strings.Contains(c.bili.client.Jar.Cookies(u)[0].String(), "test-session") {
		t.Fatal("saved session not restored")
	}
}

func TestBiliQRConfirmationAndMalformedResponses(t *testing.T) {
	for _, body := range []string{`{"code":0,"data":{"code":86101}}`, `{"code":0,"data":{"code":86090}}`, `{"code":0,"data":{"code":86038}}`, `{"code":0,"data":{}}`, `{}`} {
		f := &SourceLogin{bili: newBiliClient(), qr: nil}
		// StartSourceLogin keeps the key server-side; test a preexisting pending session.
		f.qr = &miaosic.QrLoginSession{Key: "pending-key"}
		f.bili.Transport = sourceRoundTrip(func(r *http.Request) (*http.Response, error) { return sourceReply(body), nil })
		status, raw, err := f.Poll(context.Background())
		if raw != "" || status == "confirmed" {
			t.Fatal("unconfirmed login accepted")
		}
		if (body == `{}` || body == `{"code":0,"data":{}}`) && err == nil {
			t.Fatal("malformed login accepted")
		}
	}
	f := &SourceLogin{bili: newBiliClient(), qr: &miaosic.QrLoginSession{Key: "pending-key"}}
	f.bili.Transport = sourceRoundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/poll") {
			res := sourceReply(`{"code":0,"data":{"code":0}}`)
			res.Header.Add("Set-Cookie", "SESSDATA=private-test; Domain=.bilibili.com; Path=/; Secure")
			return res, nil
		}
		if _, err := r.Cookie("SESSDATA"); err != nil {
			t.Fatal("confirmation did not reuse cookies")
		}
		return sourceReply(`{"code":0,"data":{"isLogin":true}}`), nil
	})
	status, raw, err := f.Poll(context.Background())
	if err != nil || status != "confirmed" || !strings.Contains(raw, "private-test") {
		t.Fatal("confirmation failed", status, err)
	}
}

func TestBiliCoverRejectsUnsafeDestinations(t *testing.T) {
	for _, raw := range []string{"https://127.0.0.1/bfs/a.png", "https://i0.hdslb.com.evil.test/bfs/a.png", "https://i0.hdslb.com:444/bfs/a.png", "https://user:pass@i0.hdslb.com/bfs/a.png", "http://i0.hdslb.com/bfs/a.png", "https://i0.hdslb.com/other"} {
		if _, _, err := FetchBiliCover(context.Background(), raw); err == nil {
			t.Fatal("unsafe cover accepted")
		}
	}
}

func TestLiveSourceLoginHandshake(t *testing.T) {
	if os.Getenv("TSAIO_LIVE_SOURCE_LOGIN") != "1" {
		t.Skip("opt-in public handshake, no account login")
	}
	report := map[string]any{}
	for _, provider := range LoginProviders {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		f, image, err := StartSourceLogin(ctx, provider)
		if err != nil {
			report[provider] = map[string]any{"error": err.Error()}
			cancel()
			continue
		}
		status, _, err := f.Poll(ctx)
		entry := map[string]any{"qr_generated": strings.HasPrefix(image, "data:image/png;base64,"), "status": status}
		if err != nil {
			entry["error"] = err.Error()
		}
		report[provider] = entry
		cancel()
	}
	c := NewCatalog()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	collection, err := c.Read(ctx, Reference{Provider: "bilibili", Kind: "track", ID: "BV1xx411c7mD"})
	if err == nil {
		data, kind, e := FetchBiliCover(ctx, collection.Tracks[0].Cover)
		report["bilibili_cover"] = map[string]any{"bytes": len(data), "kind": kind, "ok": e == nil}
		audio, e := c.Audio(ctx, collection.Tracks[0].Reference)
		entry := map[string]any{"sources": len(audio), "ok": e == nil}
		if e != nil {
			entry["error"] = e.Error()
		}
		report["bilibili_audio"] = entry
	} else {
		report["bilibili_read"] = err.Error()
	}
	raw, _ := json.MarshalIndent(report, "", "  ")
	t.Log(string(raw))
}

func TestRemovedSourceLogin(t *testing.T) {
	if flow, image, err := StartSourceLogin(context.Background(), "netease"); err == nil || flow != nil || image != "" {
		t.Fatal("removed platform login accepted")
	}
}
