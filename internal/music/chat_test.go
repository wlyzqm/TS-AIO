package music

import (
	"strings"
	"testing"
	"unicode/utf8"

	ts "github.com/honeybbq/teamspeak-go"
)

func TestChatCommands(t *testing.T) {
	for _, prefix := range []string{"!", "！"} {
		for _, text := range []string{"点歌 QQ 晴天", "帮助", "音量 30", "顺序 列表循环", "歌单 https://www.kuwo.cn/playlist_detail/123"} {
			got, err := ParseChat(prefix + text)
			want, expectedErr := ParseChat("!" + text)
			if err != nil || expectedErr != nil || got != want {
				t.Fatalf("full/half-width prefix mismatch %q: %+v %v", prefix+text, got, err)
			}
		}
	}
	cases := []struct{ text, kind, input, provider, action string }{{"hello", "", "", "", ""}, {"!点歌 晴天", "request", "晴天", "auto", ""}, {"!点歌 QQ 晴天", "request", "晴天", "qq", ""}, {"!play [URL=https://www.kuwo.cn/play_detail/228908]歌曲[/URL]", "request", "https://www.kuwo.cn/play_detail/228908", "auto", ""}, {"！暂停", "control", "", "", "pause"}, {"!切歌", "control", "", "", "next"}, {"!队列", "queue", "", "", ""}}
	for _, c := range cases {
		cmd, e := ParseChat(c.text)
		if e != nil || cmd.Kind != c.kind || cmd.Input != c.input || cmd.Provider != c.provider || cmd.Control.Action != c.action {
			t.Fatalf("%q: %+v %v", c.text, cmd, e)
		}
	}
	for _, text := range []string{"!音量 NaN", "!音量 nan", "!音量 101", "!顺序 invalid", "!点歌"} {
		if _, e := ParseChat(text); e == nil {
			t.Fatal("invalid command accepted", text)
		}
	}
	reply := limitChatReply(strings.Repeat("歌曲😀", 200))
	if len(reply) > 900 || !utf8.ValidString(reply) {
		t.Fatal("invalid bounded chat reply")
	}
	cmd, e := ParseChat("!顺序 列表循环")
	if e != nil || cmd.Control.Mode != "repeat_all" {
		t.Fatal(cmd, e)
	}
}

func TestChatGuidanceAndTargets(t *testing.T) {
	if strings.Count(ChatHelp, "\n") < 7 || limitChatReply(ChatHelp) != ChatHelp {
		t.Fatal("help must preserve readable complete lines")
	}
	for _, tt := range []struct {
		mode   int
		target uint64
		want   bool
	}{
		{1, 7, true}, {1, 0, true}, {1, 8, false},
		{2, 10, true}, {2, 0, true}, {2, 11, false}, {3, 0, false},
	} {
		if got := chatTarget(ts.TextMessage{TargetMode: tt.mode, TargetID: tt.target}, 7, 10); got != tt.want {
			t.Fatalf("routing %+v: %v", tt, got)
		}
	}
	settings := DefaultChatNotices()
	if settings.HelpIntervalMinutes != 30 || settings.WelcomeMode != "private" || settings.Validate() != nil {
		t.Fatal("incorrect guidance defaults")
	}
	for _, settings := range []ChatNotices{{-1, "off"}, {1441, "private"}, {30, "invalid"}} {
		if settings.Validate() == nil {
			t.Fatal("invalid settings accepted", settings)
		}
	}
}
