package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AynaLivePlayer/miaosic"
)

func TestTSAIOStandardAudioAndQualityFallback(t *testing.T) {
	mid := "003joRpF3wA7e8"
	empty := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		var call struct {
			Param struct {
				Filename []string `json:"filename"`
				SongMID  []string `json:"songmid"`
			} `json:"param"`
		}
		if err := json.Unmarshal(body["music.vkey.GetVkey.UrlGetVkey"], &call); err != nil {
			t.Error(err)
			return
		}
		expected := "M500" + mid + mid + ".mp3"
		if len(call.Param.Filename) != 2 || call.Param.Filename[0] != "M800"+mid+mid+".mp3" || call.Param.Filename[1] != expected {
			t.Errorf("unexpected quality request: %+v", call.Param)
		}
		path := "M500-demo.mp3?vkey=test"
		if empty {
			path = ""
		}
		fmt.Fprintf(w, `{"music.vkey.GetVkey.UrlGetVkey":{"code":0,"data":{"midurlinfo":[{"filename":%q,"purl":%q,"wifiurl":"unusable"}]}}}`, expected, path)
	}))
	defer server.Close()
	p := NewQQMusicProvider("qq")
	p.qimeiUpdated = true
	p.cfg.EnableSign = false
	p.cfg.Endpoint = server.URL
	p.SetContext(context.Background())
	urls, err := p.GetMediaUrl(miaosic.NewMetaData("qq", mid), miaosic.Quality320k)
	if err != nil || len(urls) != 1 || urls[0].Quality != QualityMP3128 || urls[0].Url != "https://ws.stream.qqmusic.qq.com/M500-demo.mp3?vkey=test" {
		t.Fatalf("wrong fallback: %+v %v", urls, err)
	}
	empty = true
	if _, err = p.GetMediaUrl(miaosic.NewMetaData("qq", mid), miaosic.Quality320k); err == nil {
		t.Fatal("accepted unusable wifiurl with no full purl")
	}
}

type tsaioRoundTrip func(*http.Request) (*http.Response, error)

func (f tsaioRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTSAIOSearchAfterQimeiBootstrapFailure(t *testing.T) {
	for _, tc := range []struct {
		name, existing string
		emptyResponse  bool
	}{
		{name: "failed initial bootstrap"},
		{name: "empty bootstrap response", emptyResponse: true},
		{name: "retain saved device", existing: "saved-device-qimei", emptyResponse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewQQMusicProvider("qq")
			p.device.Qimei = tc.existing
			p.SetContext(context.Background())
			p.SetTransport(tsaioRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() == "api.tencentmusic.com" {
					if !tc.emptyResponse {
						return nil, errors.New("device bootstrap unavailable")
					}
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":"{\"data\":{}}"}`))}, nil
				}
				var body struct {
					Common struct {
						Qimei string `json:"QIMEI36"`
					} `json:"comm"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body.Common.Qimei == "" || (tc.existing != "" && body.Common.Qimei != tc.existing) {
					t.Errorf("search lost device identifier after bootstrap: %q", body.Common.Qimei)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"music.search.SearchCgiService.DoSearchForQQMusicMobile":{"code":0,"data":{"body":{"item_song":[{"mid":"sample-mid","title":"sample"}]}}}}`))}, nil
			}))
			for range 2 {
				rows, err := p.Search("晴天", 1, 20)
				if err != nil || len(rows) != 1 {
					t.Fatalf("search after device bootstrap: count=%d err=%v", len(rows), err)
				}
			}
		})
	}
}

func TestTSAIOSearchUsesNumericSongType(t *testing.T) {
	const key = "music.search.SearchCgiService.DoSearchForQQMusicMobile"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		var call struct {
			Param struct {
				SearchType int `json:"search_type"`
			} `json:"param"`
		}
		if err := json.Unmarshal(body[key], &call); err != nil {
			t.Error("platform requires a numeric search type:", err)
			return
		}
		if call.Param.SearchType != 0 {
			t.Error("unexpected song type", call.Param.SearchType)
			return
		}
		fmt.Fprintf(w, `{%q:{"code":0,"data":{"body":{"item_song":[{"mid":"003joRpF3wA7e8","title":"稻香","interval":244,"singer":[{"name":"周杰伦"}]}]}}}}`, key)
	}))
	defer server.Close()
	p := NewQQMusicProvider("qq")
	p.qimeiUpdated = true
	p.cfg.EnableSign = false
	p.cfg.Endpoint = server.URL
	p.SetContext(context.Background())
	tracks, err := p.Search("稻香", 1, 20)
	if err != nil || len(tracks) != 1 || tracks[0].Title != "稻香" {
		t.Fatalf("song search: %+v %v", tracks, err)
	}
}
