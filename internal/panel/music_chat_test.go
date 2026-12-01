package panel

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
	"ts-aio/internal/music"
)

func TestChatGroupPolicyAndInactiveBot(t *testing.T) {
	c, _, e := LoadConfig(filepath.Join(t.TempDir(), "config.yaml"))
	if e != nil {
		t.Fatal(e)
	}
	a, e := NewApp(c, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	address := fakeQuery(t, func(cmd string, _ map[string]string) (string, bool) {
		if cmd == "clientinfo" {
			return "client_unique_identifier=testUID cid=1 client_type=0 client_servergroups=8\n\r", true
		}
		return "", false
	})
	_, e = a.Store.DB.Exec(`INSERT INTO servers VALUES('local','Local',?,'127.0.0.1:9987',1,'','');INSERT INTO bots VALUES('bot','local','Test',1,0,'','','')`, address)
	if e != nil {
		t.Fatal(e)
	}
	// No active runtime is required for testing the permission decision itself.
	defaults, e := a.chatPolicy(context.Background(), "bot")
	if e != nil || defaults.HelpIntervalMinutes != 30 || defaults.WelcomeMode != "private" {
		t.Fatal("missing policy defaults", defaults, e)
	}
	policy := chatPolicy{AllMembersCanRequest: true, ControlGroups: []string{"6"}}
	if !chatGroupAllowed(policy, []string{"8"}, "music.request") || chatGroupAllowed(policy, []string{"8"}, "music.control") || !chatGroupAllowed(policy, []string{"6"}, "music.control") {
		t.Fatal("request/control grants mixed")
	}
	data, _ := json.Marshal(policy)
	_, e = a.Store.DB.Exec("INSERT INTO bot_chat_policies VALUES('bot',?)", string(data))
	if e != nil {
		t.Fatal(e)
	}
	saved, e := a.chatPolicy(context.Background(), "bot")
	if e != nil || !saved.AllMembersCanRequest {
		t.Fatal(saved, e)
	}
	// Previously saved policies acquire the new defaults, while explicit zero/off persist.
	_, e = a.Store.DB.Exec("UPDATE bot_chat_policies SET policy=? WHERE bot_id='bot'", `{"all_members_can_request":true}`)
	legacy, e := a.chatPolicy(context.Background(), "bot")
	if e != nil || legacy.HelpIntervalMinutes != 30 || legacy.WelcomeMode != "private" {
		t.Fatal("legacy policy defaults", legacy, e)
	}
	_, e = a.Store.DB.Exec("UPDATE bot_chat_policies SET policy=? WHERE bot_id='bot'", `{"help_interval_minutes":0,"welcome_mode":"off"}`)
	disabled, e := a.chatPolicy(context.Background(), "bot")
	if e != nil || disabled.HelpIntervalMinutes != 0 || disabled.WelcomeMode != "off" {
		t.Fatal("disabled notices did not persist", disabled, e)
	}
	// A stopped or moved bot fails before any identity/group authorization.
	e = a.chatAccess(context.Background(), music.BotConfig{ID: "bot", ServerID: "local", ChannelID: 1}, 1, ts.TextMessage{InvokerID: 7, InvokerUID: "testUID"}, "music.request")
	if e == nil {
		t.Fatal("inactive bot accepted chat")
	}
	a.musicChat(context.Background(), "bot", 1, ts.TextMessage{InvokerID: 7, InvokerUID: "testUID"}, music.ChatCommand{Kind: "control", Control: music.PlaybackCommand{Action: "volume", Volume: 50}})
	var outcome string
	if e = a.Store.DB.QueryRow("SELECT outcome FROM audit WHERE action='CHAT control volume' AND actor='TS:testUID'").Scan(&outcome); e != nil || outcome != "error" {
		t.Fatal("chat audit missing", outcome, e)
	}
	_, e = a.Store.DB.Exec("DELETE FROM bots WHERE id='bot'")
	if e != nil {
		t.Fatal(e)
	}
	var count int
	a.Store.DB.QueryRow("SELECT count(*) FROM bot_chat_policies").Scan(&count)
	if count != 0 {
		t.Fatal("orphan chat policy")
	}
}

func TestRadioChoicesAreScopedAndExpire(t *testing.T) {
	a := &App{}
	key := radioChoiceKey{bot: "bot", uid: "alice", channel: 1}
	stations := []music.RadioStation{{ID: "cnr1", Name: "中国之声"}, {ID: "sztraffic", Name: "深圳交通广播"}}
	a.rememberRadios(key, stations)
	for _, other := range []radioChoiceKey{{bot: "bot", uid: "bob", channel: 1}, {bot: "bot", uid: "alice", channel: 2}, {bot: "other", uid: "alice", channel: 1}} {
		if _, e := a.pickRadio(other, 1); e == nil {
			t.Fatal("cross-user/channel choice accepted")
		}
	}
	if _, e := a.pickRadio(key, 3); e == nil {
		t.Fatal("invalid index accepted")
	}
	track, e := a.pickRadio(key, 2)
	if e != nil || track.Reference.ID != "sztraffic" {
		t.Fatal(track, e)
	}
	if _, e := a.pickRadio(key, 2); e == nil {
		t.Fatal("selection replay accepted")
	}
	a.rememberRadios(key, stations)
	choice := a.radioChoices[key]
	choice.expires = time.Now().Add(-time.Second)
	a.radioChoices[key] = choice
	if _, e := a.pickRadio(key, 1); e == nil {
		t.Fatal("expired selection accepted")
	}
}
