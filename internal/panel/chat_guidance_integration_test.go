package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
	"github.com/honeybbq/teamspeak-go/crypto"
	"ts-aio/internal/music"
)

// Runs only against an explicitly selected disposable panel database. Creates
// its own TS channels and clients; never controls existing music or members.
func TestLiveChatGuidance(t *testing.T) {
	configPath := os.Getenv("TSAIO_GUIDANCE_CONFIG")
	if configPath == "" {
		t.Skip("explicit isolated configuration required")
	}
	config, _, err := LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config.DataDir, "/.cache/files-live/") {
		t.Fatal("private test database required")
	}
	a, err := NewApp(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	server, err := a.Store.Server(context.Background(), os.Getenv("TSAIO_GUIDANCE_SERVER"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	query := func(command string, params map[string]string) []map[string]string {
		rows, e := a.Query.Do(ctx, server, command, params, nil)
		if e != nil {
			t.Fatal(command, e)
		}
		return rows
	}
	name := fmt.Sprintf("AIO chat check %d", time.Now().Unix())
	channel := query("channelcreate", map[string]string{"channel_name": name, "channel_codec": "5", "channel_codec_quality": "10", "channel_flag_semi_permanent": "1"})[0]["cid"]
	holding := query("channelcreate", map[string]string{"channel_name": name + " holding", "channel_codec": "5", "channel_flag_semi_permanent": "1"})[0]["cid"]
	defer func() {
		for _, cid := range []string{channel, holding} {
			clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
			_, e := a.Query.Do(clean, server, "channeldelete", map[string]string{"cid": cid, "force": "0"}, nil)
			stop()
			if e != nil {
				t.Error("test channel cleanup", cid, e)
			}
		}
	}()
	cid, _ := strconv.ParseInt(channel, 10, 64)
	identity, err := crypto.GenerateIdentity(8)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("guidance-%d", time.Now().Unix())
	_, err = a.Store.DB.Exec("INSERT INTO bots VALUES(?,?,?,?,0,?,'','')", id, server.ID, "AIO Guide Check", cid, a.Store.Encrypt(identity.String()))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Store.DB.Exec("DELETE FROM bots WHERE id=?", id)
	policy := chatPolicy{ChatNotices: music.ChatNotices{HelpIntervalMinutes: 1, WelcomeMode: "private"}, AllMembersCanRequest: true}
	save := func() {
		raw, _ := json.Marshal(policy)
		_, e := a.Store.DB.Exec("INSERT INTO bot_chat_policies VALUES(?,?) ON CONFLICT(bot_id) DO UPDATE SET policy=excluded.policy", id, string(raw))
		if e != nil {
			t.Fatal(e)
		}
		a.Bots.UpdateChatNotices(id, policy.ChatNotices)
	}
	save()
	b, err := a.botConfig(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Bots.Start(b); err != nil {
		t.Fatal(err)
	}
	defer a.Bots.Stop(id)
	for a.Bots.Status(id).State != "connected" {
		if ctx.Err() != nil {
			t.Fatal("bot connect", a.Bots.Status(id))
		}
		time.Sleep(50 * time.Millisecond)
	}
	botID := a.Bots.Status(id).ClientID
	connect := func(nickname, initial string) (*ts.Client, chan ts.TextMessage) {
		identity, e := crypto.GenerateIdentity(8)
		if e != nil {
			t.Fatal(e)
		}
		c := ts.NewClient(identity, server.VoiceAddress, nickname, ts.WithDefaultChannel(initial), ts.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		messages := make(chan ts.TextMessage, 32)
		c.OnTextMessage(func(m ts.TextMessage) {
			if m.InvokerID == botID {
				select {
				case messages <- m:
				default:
				}
			}
		})
		if e = c.Connect(); e != nil {
			t.Fatal(e)
		}
		if e = c.WaitConnected(ctx); e != nil {
			c.Disconnect()
			t.Fatal(e)
		}
		return c, messages
	}
	actor, messages := connect("AIO guide visitor", name+" holding")
	defer actor.Disconnect()
	wait := func(mode int, contains string, timeout time.Duration) ts.TextMessage {
		deadline := time.NewTimer(timeout)
		defer deadline.Stop()
		for {
			select {
			case msg := <-messages:
				if msg.TargetMode == mode && strings.Contains(msg.Message, contains) {
					return msg
				}
			case <-deadline.C:
				t.Fatalf("missing message mode=%d text=%s status=%+v", mode, contains, a.Bots.Status(id))
				return ts.TextMessage{}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
				return ts.TextMessage{}
			}
		}
	}
	move := func(target string) {
		query("clientmove", map[string]string{"clid": strconv.Itoa(int(actor.ClientID())), "cid": target})
	}
	move(channel)
	welcome := wait(1, "欢迎", 10*time.Second)
	if strings.Count(welcome.Message, "\n") < 7 {
		t.Fatal("welcome lost newlines")
	}
	if err = actor.SendTextMessage(1, uint64(botID), "!帮助"); err != nil {
		t.Fatal(err)
	}
	help := wait(1, "点歌台 · 使用帮助", 10*time.Second)
	if help.Message != music.ChatHelp {
		t.Fatal("private help mismatch")
	}
	time.Sleep(450 * time.Millisecond)
	if err = actor.SendTextMessage(2, uint64(cid), "!音量 23"); err != nil {
		t.Fatal(err)
	}
	wait(1, "没有此频道", 10*time.Second)
	info := query("clientinfo", map[string]string{"clid": strconv.Itoa(int(actor.ClientID()))})[0]
	policy.ControlGroups = strings.Split(info["client_servergroups"], ",")
	save()
	time.Sleep(450 * time.Millisecond)
	if err = actor.SendTextMessage(1, uint64(botID), "!音量 23"); err != nil {
		t.Fatal(err)
	}
	wait(1, "播放控制已执行", 10*time.Second)
	if a.Bots.Playback(id, 0).Volume != 23 {
		t.Fatal("private control not applied")
	}
	move(holding)
	time.Sleep(450 * time.Millisecond)
	if err = actor.SendTextMessage(1, uint64(botID), "!音量 24"); err != nil {
		t.Fatal(err)
	}
	wait(1, "播放控制已执行", 10*time.Second)
	policy.ControlGroups = nil
	save()
	time.Sleep(450 * time.Millisecond)
	if err = actor.SendTextMessage(1, uint64(botID), "!队列"); err != nil {
		t.Fatal(err)
	}
	wait(1, "没有此频道", 10*time.Second)
	move(channel)
	policy.WelcomeMode = "channel"
	save()
	newcomer, _ := connect("AIO guide new member", name)
	defer newcomer.Disconnect()
	wait(2, "欢迎", 10*time.Second)
	t.Log("private help, channel control denial, authorized cross-channel private control, revocation and channel welcome passed; waiting for one-minute timer")
	wait(2, "点歌台 · 使用帮助", 65*time.Second)
	policy.HelpIntervalMinutes = 0
	policy.WelcomeMode = "off"
	save()
	result := map[string]any{"private_welcome_newlines": strings.Count(welcome.Message, "\n"), "private_help": true, "channel_control_authorization": true, "cross_channel_private_control_and_revoke": true, "channel_welcome": true, "periodic_help_minutes": 1, "disable_settings_saved": true, "scope": "Disposable TS channels, clients and isolated DB only; existing music untouched"}
	raw, _ := json.MarshalIndent(result, "", "  ")
	t.Log(string(raw))
}
