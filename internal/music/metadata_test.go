package music

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSongMetadataAndAvatar(t *testing.T) {
	p := Playback{State: "playing", Current: &QueueTrack{Track: Track{Title: strings.Repeat("晴天", 100) + "\n", Artists: []string{"周杰伦"}, Cover: "https://i.scdn.co/image/example"}}}
	desc, cover := songMetadata(p)
	if !utf8.ValidString(desc) || len(desc) > 200 || !strings.HasPrefix(desc, "正在播放") || strings.Contains(desc, "\n") || cover != p.Current.Track.Cover {
		t.Fatalf("bad metadata: %q %q", desc, cover)
	}
	p.Paused = true
	if desc, _ = songMetadata(p); !strings.HasPrefix(desc, "已暂停") {
		t.Fatal(desc)
	}
	if desc, cover = songMetadata(Playback{}); desc != "待机" || cover != "" {
		t.Fatal(desc, cover)
	}
	src := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			src.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	for _, input := range [][]byte{nil, buf.Bytes()} {
		data, err := avatarImage(input)
		if err != nil || len(data) > 64<<10 {
			t.Fatal(len(data), err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width != 192 || cfg.Height != 192 {
			t.Fatal(cfg, err)
		}
	}
	// A tiny compressed input claiming enormous dimensions must fail before decoding pixels.
	large := bytes.Clone(buf.Bytes())
	binary.BigEndian.PutUint32(large[16:20], 100000)
	binary.BigEndian.PutUint32(large[20:24], 100000)
	binary.BigEndian.PutUint32(large[29:33], crc32.ChecksumIEEE(large[12:29]))
	if _, err := avatarImage(large); err == nil || !strings.Contains(err.Error(), "像素") {
		t.Fatal("oversized image accepted", err)
	}
	for _, raw := range []string{"https://i.scdn.co/image/abc", "https://i.ytimg.com/vi/abc/default.jpg"} {
		u, _ := url.Parse(raw)
		if !coverCDN(u) {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{"http://i.scdn.co/image/abc", "https://i.scdn.co.evil.test/a", "https://i.scdn.co:8080/a", "https://user@i.scdn.co/a", "https://127.0.0.1/a"} {
		u, _ := url.Parse(raw)
		if coverCDN(u) {
			t.Fatal(raw)
		}
	}
}
