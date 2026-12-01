package music

import "testing"

func TestIdentify(t *testing.T) {
	cases := []struct{ url, provider, kind, id string }{
		{"https://y.qq.com/n/ryqq/songDetail/003aAYrm3GE0Ac", "qq", "track", "003aAYrm3GE0Ac"},
		{"https://y.qq.com/n/ryqq/playlist/123", "qq", "playlist", "123"},
		{"https://www.kuwo.cn/play_detail/440613", "kuwo", "track", "440613"},
		{"https://www.kuwo.cn/playlist_detail/123", "kuwo", "playlist", "123"},
		{"https://www.kugou.com/song/#hash=0123456789ABCDEF0123456789ABCDEF", "kugou", "track", "0123456789ABCDEF0123456789ABCDEF"},
		{"https://www.kugou.com/yy/special/single.html?gcid=abcd", "kugou", "playlist", "gcid_abcd"},
		{"spotify:track:4uLU6hMCjMI75M1A2tKUQC", "spotify", "track", "4uLU6hMCjMI75M1A2tKUQC"},
		{"https://open.spotify.com/intl-de/playlist/37i9dQZF1DXcBWIGoYBM5M", "spotify", "playlist", "37i9dQZF1DXcBWIGoYBM5M"},
		{"https://youtu.be/dQw4w9WgXcQ?si=abc", "youtube", "track", "dQw4w9WgXcQ"},
		{"https://music.youtube.com/playlist?list=PLabcd", "youtube_music", "playlist", "PLabcd"},
		{"https://soundcloud.com/artist/song", "soundcloud", "track", "artist/song"},
		{"https://soundcloud.com/artist/sets/album", "soundcloud", "playlist", "artist/sets/album"},
	}
	for _, c := range cases {
		ref, err := Identify(c.url, "", "")
		if err != nil || ref.Provider != c.provider || ref.Kind != c.kind || ref.ID != c.id {
			t.Errorf("%s: %+v %v", c.url, ref, err)
		}
	}
	for _, bad := range []string{"https://music.163.com.evil.test/song?id=123", "https://music.163.com@evil.test/song?id=123", "file:///etc/passwd", "https://127.0.0.1/song?id=123", "123", "https://y.qq.com/n/ryqq/songDetail/invalid"} {
		if _, err := Identify(bad, "", ""); err == nil {
			t.Error("accepted", bad)
		}
	}
	if _, err := Identify("https://www.kuwo.cn/play_detail/440613", "qq", "track"); err == nil {
		t.Fatal("provider mismatch accepted")
	}
	if ref, err := Identify("123", "kuwo", "playlist"); err != nil || ref.Kind != "playlist" {
		t.Fatal("explicit ID rejected")
	}
}

func TestRemovedSourceReferences(t *testing.T) {
	for _, input := range []string{"https://music.163.com/#/song?id=123", "https://music.163.com/playlist?id=123", "https://y.music.163.com/m/song?id=123"} {
		if _, err := Identify(input, "", ""); err == nil {
			t.Fatal("removed platform link accepted", input)
		}
	}
	if _, err := Identify("123", "netease", "track"); err == nil {
		t.Fatal("removed platform ID accepted")
	}
}
