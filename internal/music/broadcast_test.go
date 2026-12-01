package music

import (
	"context"
	"os"
	"testing"
	"time"
	"ts-aio/internal/audio"
)

func TestBroadcastReferences(t *testing.T) {
	for _, v := range []struct{ input, provider, kind, id string }{
		{"BV1GJ411x7h7", "bilibili", "track", "BV1GJ411x7h7"},
		{"BV1GJ411x7h7:2", "bilibili", "track", "BV1GJ411x7h7:2"},
		{"season:2142762:3662502", "bilibili", "playlist", "season:2142762:3662502"},
		{"https://www.bilibili.com/video/BV1GJ411x7h7?p=2", "bilibili", "track", "BV1GJ411x7h7:2"},
		{"https://space.bilibili.com/2142762/lists/3662502?type=season", "bilibili", "playlist", "season:2142762:3662502"},
		{"https://space.bilibili.com/1958703906/channel/seriesdetail?sid=547718", "bilibili", "playlist", "series:1958703906:547718"},
		{"https://benprunty.bandcamp.com/track/lanius-battle", "bandcamp", "track", "benprunty.bandcamp.com/track/lanius-battle"},
	} {
		r, e := Identify(v.input, v.provider, v.kind)
		if e != nil || r.ID != v.id {
			t.Fatalf("%s: %v %v", v.input, r, e)
		}
	}
	for _, s := range []string{"https://evil.bandcamp.com.evil/track/a", "https://www.bilibili.com/video/../../etc/passwd"} {
		if _, e := Identify(s, "", ""); e == nil {
			t.Fatal("invalid source", s)
		}
	}
	for _, s := range []string{"！点播 BV1GJ411x7h7", "！点播合集 season:2142762:3662502", "！电台", "！电台 groovesalad"} {
		cmd, e := ParseChat(s)
		if e != nil || cmd.Kind == "" {
			t.Fatal(s, cmd, e)
		}
	}
	for name, id := range map[string]string{"中国之声": "cnr1", "深圳交通": "sztraffic", "交通 深圳": "sztraffic", "深圳交通廣播": "sztraffic"} {
		rows, e := NewCatalog().Radios(context.Background(), name)
		if e != nil || len(rows) != 1 || rows[0].ID != id {
			t.Fatal("verified radio selection", name, rows, e)
		}
	}
	for _, value := range []string{"！电台 选 2", "！电台 2"} {
		cmd, e := ParseChat(value)
		if e != nil || cmd.RadioChoice != 2 {
			t.Fatal(value, cmd, e)
		}
	}
	for _, value := range []string{"！电台 选 0", "！电台 选 11", "！电台 选 错误"} {
		if _, e := ParseChat(value); e == nil {
			t.Fatal("invalid radio choice", value)
		}
	}
	if len(ChatHelp) > 900 {
		t.Fatal("help would be truncated")
	}
	ctrl, _ := audio.NewControl(50)
	r := &botRun{control: ctrl, status: BotStatus{State: "connected", ChannelID: 1}, playback: Playback{Current: &QueueTrack{Track: Track{Reference: Reference{Provider: "radio"}}}}}
	b := &Bots{runs: map[string]*botRun{"b": r}}
	if b.Control("b", 1, PlaybackCommand{Action: "pause"}) == nil {
		t.Fatal("radio pause accepted")
	}
}
func TestLiveBroadcastSources(t *testing.T) {
	if os.Getenv("TSAIO_TEST_BROADCAST") != "1" {
		t.Skip("opt-in live audit")
	}
	c := NewCatalog()
	c.Proxy = "http://127.0.0.1:1080"
	c.YTDLP = "/opt/TS-AIO/dist/tools/yt-dlp"
	c.JSRuntime = "node:/usr/bin/node"
	dir, e := os.MkdirTemp("/opt/TS-AIO/.cache", "broadcast-audit-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	m, e := NewMedia(dir, "/usr/bin/ffmpeg", func() *Catalog { return c })
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	for _, ref := range []Reference{{Provider: "bilibili", Kind: "track", ID: "BV1GJ411x7h7"}, {Provider: "bandcamp", Kind: "track", ID: "benprunty.bandcamp.com/track/lanius-battle"}, {Provider: "bilibili", Kind: "playlist", ID: "season:2142762:3662502"}} {
		if only := os.Getenv("TSAIO_BROADCAST_ONLY"); only != "" && ref.Provider != only {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		row := map[string]any{"provider": ref.Provider, "id": ref.ID, "kind": ref.Kind}
		coll, e := c.Read(ctx, ref)
		if e == nil {
			row["title"] = coll.Title
			row["total"] = coll.Total
			if ref.Kind == "track" {
				var path string
				var loud audio.Loudness
				path, loud, _, e = m.Prepare(ctx, ref, coll.Tracks[0].DurationMS, coll.Tracks[0])
				if e == nil {
					row["decoded_ms"] = loud.DurationMS
					os.Remove(path)
				}
			}
		}
		if e != nil {
			row["error"] = e.Error()
			t.Error(e)
		}
		cancel()
		t.Log(row)
	}
	for _, s := range radioPresets {
		if only := os.Getenv("TSAIO_BROADCAST_ONLY"); only != "" && only != "radio" {
			continue
		}
		if target := os.Getenv("TSAIO_RADIO_ID"); target != "" && s.ID != target {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		ctrl, _ := audio.NewControl(50)
		item := QueueTrack{ID: "radio-test", Track: s.Track()}
		r := &botRun{control: ctrl, status: BotStatus{State: "connected", ChannelID: 1}, playback: Playback{Current: &item}}
		packets := 0
		stats, e := r.playRadio(ctx, m, item, 1, func([]byte) error {
			packets++
			if packets == 150 {
				cancel()
			}
			return nil
		})
		cancel()
		row := map[string]any{"radio": s.ID, "name": s.Name, "packets": packets, "audio_ms": stats.AudioMS}
		if packets < 150 {
			row["error"] = e.Error()
			t.Error(s.ID, e)
		}
		t.Log(row)
	}
}
