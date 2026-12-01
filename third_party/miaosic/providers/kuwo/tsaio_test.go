package kuwo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/AynaLivePlayer/miaosic"
	"github.com/go-resty/resty/v2"
)

func TestTSAIOPlaylistPagination(t *testing.T) {
	repeated := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("pn"))
		if repeated {
			page = 0
		}
		songs := []map[string]string{}
		for i := page * 100; i < min((page+1)*100, 273); i++ {
			songs = append(songs, map[string]string{"id": strconv.Itoa(i + 1), "name": fmt.Sprint("Track ", i+1), "artist": "Artist"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total": 273, "title": "All pages", "musiclist": songs})
	}))
	defer server.Close()
	p := NewKuwo()
	p.client.SetPreRequestHook(func(_ *resty.Client, r *http.Request) error {
		r.URL.Scheme = "http"
		r.URL.Host = server.Listener.Addr().String()
		return nil
	})
	p.SetContext(context.Background())
	list, err := p.GetPlaylist(miaosic.NewMetaData("kuwo", "123"))
	if err != nil || !list.Complete || len(list.Medias) != 273 || list.Medias[272].Meta.Identifier != "273" {
		t.Fatalf("playlist truncated: %+v %v", list, err)
	}
	repeated = true
	if _, err = p.GetPlaylist(miaosic.NewMetaData("kuwo", "123")); err == nil {
		t.Fatal("repeated page accepted as complete playlist")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.SetContext(ctx)
	if _, err = p.GetPlaylist(miaosic.NewMetaData("kuwo", "123")); err == nil {
		t.Fatal("cancellation ignored")
	}
}

func TestTSAIOLyricTimeAndSearchMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi/v1/www/lyric/getlyric" {
			fmt.Fprint(w, `{"code":200,"data":{"lrclist":[{"time":"125.52","lineLyric":"Example"}]}}`)
			return
		}
		fmt.Fprint(w, `{"abslist":[{"SONGNAME":"Example","DURATION":"269","DC_TARGETID":"123","ARTIST":"Artist"}]}`)
	}))
	defer server.Close()
	p := NewKuwo()
	p.client.SetPreRequestHook(func(_ *resty.Client, r *http.Request) error {
		r.URL.Scheme = "http"
		r.URL.Host = server.Listener.Addr().String()
		return nil
	})
	tracks, e := p.Search("Example", 1, 20)
	if e != nil || len(tracks) != 1 || tracks[0].DurationMS != 269000 || tracks[0].Cover.Url != "" {
		t.Fatalf("invalid search metadata: %+v %v", tracks, e)
	}
	lyrics, e := p.GetMediaLyric(miaosic.NewMetaData("kuwo", "123"))
	if e != nil || len(lyrics) != 1 || len(lyrics[0].Content) != 1 || lyrics[0].Content[0].Time != 125.52 {
		t.Fatalf("invalid lyric timestamp: %+v %v", lyrics, e)
	}
}

func TestTSAIOTrackDuration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"musicrid":"MUSIC_228908","name":"晴天","artist":"周杰伦","duration":269}}`)
	}))
	defer server.Close()
	p := NewKuwo()
	p.SetContext(context.Background())
	p.client.SetPreRequestHook(func(_ *resty.Client, r *http.Request) error {
		r.URL.Scheme = "http"
		r.URL.Host = server.Listener.Addr().String()
		return nil
	})
	info, err := p.GetMediaInfo(miaosic.NewMetaData("kuwo", "228908"))
	if err != nil || info.DurationMS != 269000 {
		t.Fatalf("wrong track duration: %+v %v", info, err)
	}
}
