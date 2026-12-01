package kugou

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AynaLivePlayer/miaosic"
	"github.com/go-resty/resty/v2"
)

func TestTSAIOSignedTrackMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		params := map[string]interface{}{}
		for k, values := range r.URL.Query() {
			if k != "signature" {
				params[k] = values[0]
			}
		}
		if r.URL.Path != "/v2/get_res_privilege/lite" || r.Header.Get("x-router") != "media.store.kugou.com" || r.URL.Query().Get("signature") != signatureAndroidParams(signkey, params, string(body)) {
			t.Error("metadata request missing gateway routing or valid signature")
		}
		io.WriteString(w, `{"status":1,"data":[{"name":"Artist - Title","singername":"Artist","albumname":"Album","info":{"duration":223503,"image":"https://example.com/{size}.jpg","imgsize":[400]}}]}`)
	}))
	defer server.Close()
	p := NewKugou(false)
	p.SetContext(context.Background())
	p.client.SetPreRequestHook(func(_ *resty.Client, r *http.Request) error {
		r.URL.Scheme = "http"
		r.URL.Host = server.Listener.Addr().String()
		return nil
	})
	info, err := p.GetMediaInfo(miaosic.NewMetaData("kugou", "8909e1809908cd8e3bf6cf85d98b93f0"))
	if err != nil || info.Title != "Title" || info.DurationMS != 223503 {
		t.Fatalf("wrong metadata: %+v %v", info, err)
	}
}

func TestTSAIOFullAudioFallback(t *testing.T) {
	reject := false
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		q := r.URL.Query()
		params := map[string]interface{}{}
		for k, values := range q {
			if k != "signature" {
				params[k] = values[0]
			}
		}
		if r.URL.Path != "/v5/url" || r.Header.Get("x-router") != "trackercdn.kugou.com" || q.Get("IsFreePart") != "0" || q.Get("clientver") != "11430" || q.Get("signature") != signatureAndroidParams(signkey, params, "") {
			t.Error("wrong full audio gateway request")
		}
		if q.Get("quality") == "320" {
			io.WriteString(w, `{"status":2}`)
			return
		}
		if reject {
			io.WriteString(w, `{"status":1,"is_free_part":1,"url":["https://audio.example/preview.mp3"]}`)
			return
		}
		io.WriteString(w, `{"status":1,"url":["https://audio.example/full.mp3"]}`)
	}))
	defer server.Close()
	p := NewKugou(false)
	p.SetContext(context.Background())
	p.client.SetPreRequestHook(func(_ *resty.Client, r *http.Request) error {
		r.URL.Scheme = "http"
		r.URL.Host = server.Listener.Addr().String()
		return nil
	})
	urls, err := p.GetMediaUrl(miaosic.NewMetaData("kugou", "12a5e03aa5d8b3924d6e5fff7682aa3a"), miaosic.Quality320k)
	if err != nil || len(urls) != 1 || urls[0].Quality != Quality128k || requests != 2 {
		t.Fatalf("fallback: %+v %v requests=%d", urls, err, requests)
	}
	reject = true
	if _, err = p.GetMediaUrl(miaosic.NewMetaData("kugou", "12a5e03aa5d8b3924d6e5fff7682aa3a"), miaosic.Quality128k); err == nil {
		t.Fatal("accepted explicit preview")
	}
}
