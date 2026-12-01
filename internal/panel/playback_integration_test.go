package panel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
	"github.com/honeybbq/teamspeak-go/crypto"
	"ts-aio/internal/music"
)

// Explicitly opted-in test against the running panel, with an independent voice
// receiver. Refuses occupied channels and stops playback if another user arrives.
func TestLivePanelMusicPlayback(t *testing.T) { testLivePanelMusic(t, false) }
func TestLivePanelMusicChat(t *testing.T)     { testLivePanelMusic(t, true) }
func testLivePanelMusic(t *testing.T, chat bool) {
	base := os.Getenv("TSAIO_TEST_PANEL_URL")
	if base == "" {
		t.Skip("explicit live panel test opt-in required")
	}
	configPath := os.Getenv("TSAIO_TEST_CONFIG")
	if configPath == "" {
		t.Fatal("explicit config path required")
	}
	config, _, e := LoadConfig(configPath)
	if e != nil {
		t.Fatal(e)
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 35 * time.Second}
	csrf := ""
	call := func(method, path string, body any, out any) error {
		b, _ := json.Marshal(body)
		r, e := http.NewRequest(method, base+"/api"+path, bytes.NewReader(b))
		if e != nil {
			return e
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		response, e := client.Do(r)
		if e != nil {
			return e
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			data, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
			return fmt.Errorf("%s %s: %d %s", method, path, response.StatusCode, data)
		}
		if out != nil {
			return json.NewDecoder(response.Body).Decode(out)
		}
		return nil
	}
	var principal Principal
	if e = call("POST", "/login", map[string]string{"username": config.Admin.Username, "password": config.Admin.Password}, &principal); e != nil {
		t.Fatal(e)
	}
	csrf = principal.CSRF
	defer call("POST", "/logout", map[string]string{}, nil)
	var bots []struct {
		ID        string          `json:"id"`
		ServerID  string          `json:"server_id"`
		ChannelID int64           `json:"channel_id"`
		Status    music.BotStatus `json:"status"`
	}
	if e = call("GET", "/bots", nil, &bots); e != nil {
		t.Fatal(e)
	}
	if len(bots) != 1 || bots[0].Status.State != "connected" {
		t.Fatal("test requires exactly one connected bot")
	}
	bot := bots[0]
	var current struct {
		Playback music.Playback `json:"playback"`
	}
	if e = call("GET", "/bots/"+bot.ID+"/playback", nil, &current); e != nil {
		t.Fatal(e)
	}
	if current.Playback.Current != nil || current.Playback.Total != 0 {
		t.Fatal("existing playback queue; test will not replace it")
	}
	type voiceServer struct {
		ID           string `json:"id"`
		VoiceAddress string `json:"voice_address"`
	}
	var servers []voiceServer
	if e = call("GET", "/servers", nil, &servers); e != nil {
		t.Fatal(e)
	}
	var server voiceServer
	for _, s := range servers {
		if s.ID == bot.ServerID {
			server = s
		}
	}
	if server.ID == "" {
		t.Fatal("bot server missing")
	}
	type queryRows struct {
		Rows []map[string]string `json:"rows"`
	}
	var channels queryRows
	if e = call("POST", "/servers/"+server.ID+"/commands/channelinfo", map[string]any{"params": map[string]string{"cid": strconv.FormatInt(bot.ChannelID, 10)}}, &channels); e != nil {
		t.Fatal(e)
	}
	if len(channels.Rows) != 1 || channels.Rows[0]["channel_codec"] != "5" {
		t.Fatal("Opus Music channel required")
	}
	var members queryRows
	checkMembers := func(receiverID uint16) error {
		if e := call("POST", "/servers/"+server.ID+"/commands/clientlist", map[string]any{"params": map[string]string{}}, &members); e != nil {
			return e
		}
		for _, m := range members.Rows {
			if m["client_type"] == "0" && m["cid"] == strconv.FormatInt(bot.ChannelID, 10) && m["clid"] != strconv.Itoa(int(bot.Status.ClientID)) && m["clid"] != strconv.Itoa(int(receiverID)) {
				return fmt.Errorf("channel occupied; no test audio permitted")
			}
		}
		return nil
	}
	if e = checkMembers(0); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var preview bytes.Buffer
	var previewResponse *http.Response
	var previewDone chan struct{}
	if os.Getenv("TSAIO_TEST_PREVIEW") == "1" {
		request, err := http.NewRequestWithContext(ctx, "GET", base+"/api/bots/"+bot.ID+"/preview", nil)
		if err != nil {
			t.Fatal(err)
		}
		previewResponse, err = (&http.Client{Jar: jar}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if previewResponse.StatusCode != 200 {
			previewResponse.Body.Close()
			t.Fatal("preview HTTP", previewResponse.StatusCode)
		}
		previewDone = make(chan struct{})
		go func() { defer close(previewDone); io.Copy(&preview, io.LimitReader(previewResponse.Body, 4<<20)) }()
		defer func() { previewResponse.Body.Close(); <-previewDone }()
	}
	identity, e := crypto.GenerateIdentity(8)
	if e != nil {
		t.Fatal(e)
	}
	var mu sync.Mutex
	packets := [][]byte{}
	wrongCodec := false
	receiver := ts.NewClient(identity, server.VoiceAddress, "TS-AIO Playback Check", ts.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), ts.WithDefaultChannel(channels.Rows[0]["channel_name"]), ts.WithVoiceHandler(func(packet ts.VoicePacket) {
		if packet.ClientID != bot.Status.ClientID || len(packet.Data) == 0 {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if packet.Codec != 5 {
			wrongCodec = true
		}
		if len(packets) < 2000 {
			packets = append(packets, append([]byte(nil), packet.Data...))
		}
	}))
	if e = receiver.Connect(); e != nil {
		t.Fatal(e)
	}
	defer receiver.Disconnect()
	if e = receiver.WaitConnected(ctx); e != nil {
		t.Fatal(e)
	}
	info, e := receiver.GetClientInfo(receiver.ClientID())
	if e != nil || info["cid"] != strconv.FormatInt(bot.ChannelID, 10) {
		t.Fatal("receiver channel not verified", e)
	}
	if e = checkMembers(receiver.ClientID()); e != nil {
		t.Fatal(e)
	}
	initialVolume := current.Playback.Volume
	defer call("POST", "/bots/"+bot.ID+"/playback", music.PlaybackCommand{Action: "mode", Mode: current.Playback.Mode}, nil)
	defer call("POST", "/bots/"+bot.ID+"/playback", music.PlaybackCommand{Action: "volume", Volume: initialVolume}, nil)
	stop := func() { _ = call("POST", "/bots/"+bot.ID+"/playback", music.PlaybackCommand{Action: "stop"}, nil) }
	defer stop()
	occupied := make(chan struct{}, 1)
	entered := func(id uint16, channel uint64) {
		if channel == uint64(bot.ChannelID) && id != receiver.ClientID() && id != bot.Status.ClientID {
			select {
			case occupied <- struct{}{}:
			default:
			}
			stop()
		}
	}
	receiver.OnClientEnter(func(c ts.ClientInfo) {
		if c.Type == 0 {
			entered(c.ID, c.ChannelID)
		}
	})
	receiver.OnClientMoved(func(c ts.ClientMovedEvent) { entered(c.ID, c.TargetChannelID) })
	if chat {
		testLiveChatCommands(t, ctx, call, receiver, bot.ID, bot.Status.UID, uint64(bot.ChannelID), info["client_servergroups"], occupied)
		return
	}

	initialBotInfo, e := receiver.GetClientInfo(bot.Status.ClientID)
	if e != nil {
		t.Fatal(e)
	}
	var songs []music.Track
	if raw := os.Getenv("TSAIO_TEST_PLAYBACK_URL"); raw != "" {
		var collection music.Collection
		if e = call("GET", "/music/resolve?url="+url.QueryEscape(raw), nil, &collection); e != nil {
			t.Fatal(e)
		}
		songs = collection.Tracks
	} else {
		e = call("GET", "/music/search?provider=kuwo&q=%E6%99%B4%E5%A4%A9", nil, &songs)
	}
	if e != nil || len(songs) == 0 {
		t.Fatal("music lookup failed", e)
	}
	if e = call("POST", "/bots/"+bot.ID+"/playback", music.PlaybackCommand{Action: "volume", Volume: 30}, nil); e != nil {
		t.Fatal(e)
	}
	if e = call("POST", "/bots/"+bot.ID+"/queue", map[string]any{"track": songs[0]}, nil); e != nil {
		t.Fatal(e)
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	first := time.Time{}
	for {
		select {
		case <-ctx.Done():
			t.Fatal("playback timeout", ctx.Err())
		case <-occupied:
			t.Fatal("listener joined; test stopped")
		case <-ticker.C:
		}
		if e = call("GET", "/bots/"+bot.ID+"/playback", nil, &current); e != nil {
			t.Fatal(e)
		}
		if current.Playback.Error != "" {
			t.Fatal(current.Playback.Error)
		}
		mu.Lock()
		count := len(packets)
		mu.Unlock()
		if count > 0 && first.IsZero() {
			first = time.Now()
		}
		if count >= 400 {
			break
		}
	}
	botInfo, e := receiver.GetClientInfo(bot.Status.ClientID)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(botInfo["client_description"], songs[0].Title) || !strings.HasPrefix(botInfo["client_description"], "正在播放") {
		t.Fatal("native song description missing", botInfo["client_description"])
	}
	if songs[0].Cover != "" && (len(botInfo["client_flag_avatar"]) != 32 || botInfo["client_flag_avatar"] == initialBotInfo["client_flag_avatar"]) {
		t.Fatal("native cover avatar not updated", botInfo["client_flag_avatar"])
	}
	if songs[0].Cover == "" {
		t.Log("native_cover: provider supplied no artwork; cover synchronization was not exercised")
	}
	t.Logf("native_metadata: description=%q avatar_md5=%s", botInfo["client_description"], botInfo["client_flag_avatar"])
	if songs[0].Reference.Provider == "spotify" {
		if current.Playback.ActualSource == nil || current.Playback.ActualSource.Reference.Provider == "spotify" || current.Playback.Current == nil || current.Playback.Current.Track.Reference.Provider != "spotify" {
			t.Fatal("missing actual-source attribution")
		}
		t.Logf("Spotify actual source: %s %q", current.Playback.ActualSource.Reference.Provider, current.Playback.ActualSource.Title)
	}
	if e = call("POST", "/bots/"+bot.ID+"/playback", music.PlaybackCommand{Action: "pause"}, nil); e != nil {
		t.Fatal(e)
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	pausedCount := len(packets)
	mu.Unlock()
	time.Sleep(6 * time.Second)
	mu.Lock()
	afterPause := len(packets)
	mu.Unlock()
	if afterPause != pausedCount {
		t.Fatal("audio continued during pause", pausedCount, afterPause)
	}
	botInfo, e = receiver.GetClientInfo(bot.Status.ClientID)
	if e != nil || !strings.HasPrefix(botInfo["client_description"], "已暂停") {
		t.Fatal("paused description not synchronized", e, botInfo["client_description"])
	}
	if e = call("POST", "/bots/"+bot.ID+"/playback", music.PlaybackCommand{Action: "resume"}, nil); e != nil {
		t.Fatal(e)
	}
	time.Sleep(6 * time.Second)
	botInfo, e = receiver.GetClientInfo(bot.Status.ClientID)
	if e != nil || !strings.HasPrefix(botInfo["client_description"], "正在播放") {
		t.Fatal("resumed description not synchronized", e, botInfo["client_description"])
	}
	stop()
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	captured := append([][]byte(nil), packets...)
	badCodec := wrongCodec
	mu.Unlock()
	if badCodec || len(captured) <= pausedCount {
		t.Fatal("codec/resume failed")
	}
	file := filepath.Join(t.TempDir(), "capture.opus")
	if e = os.WriteFile(file, playbackOpus(captured), 0600); e != nil {
		t.Fatal(e)
	}
	pcm, e := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-i", file, "-f", "f32le", "-ac", "2", "-ar", "48000", "pipe:1").Output()
	if e != nil {
		t.Fatal("receiver audio failed independent decode", e)
	}
	if previewResponse != nil {
		previewResponse.Body.Close()
		<-previewDone
		decode := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-i", "pipe:0", "-f", "f32le", "-ac", "2", "-ar", "48000", "pipe:1")
		decode.Stdin = bytes.NewReader(preview.Bytes())
		previewPCM, err := decode.Output()
		// The TS capture header trims the encoder's 312 startup samples. A live
		// preview can join mid-song and therefore has zero pre-skip.
		if err != nil || len(previewPCM) < 312*8 || !bytes.Equal(previewPCM[312*8:], pcm) {
			t.Fatalf("browser stream differs from TS receiver: preview_bytes=%d receiver_bytes=%d err=%v", len(previewPCM), len(pcm), err)
		}
		t.Logf("preview: HTTP Ogg decoded %.2f seconds, PCM matches independent TS receiver exactly", float64(len(previewPCM))/8/48000)
	}
	var energy, peak float64
	for i := 0; i+4 <= len(pcm); i += 4 {
		x := float64(math.Float32frombits(binary.LittleEndian.Uint32(pcm[i:])))
		energy += x * x
		peak = math.Max(peak, math.Abs(x))
	}
	rms := math.Sqrt(energy / float64(len(pcm)/4))
	if rms < 0.00001 || peak >= 1 {
		t.Fatal("silent or clipped receiver audio", rms, peak)
	}
	time.Sleep(6 * time.Second)
	botInfo, e = receiver.GetClientInfo(bot.Status.ClientID)
	if e != nil || botInfo["client_description"] != "待机" || botInfo["client_flag_avatar"] != initialBotInfo["client_flag_avatar"] {
		t.Fatal("idle metadata not restored", e, botInfo["client_description"], botInfo["client_flag_avatar"])
	}
	t.Logf("native_metadata: pause/resume/idle description and idle avatar passed; track_cover_checked=%t", songs[0].Cover != "")
	t.Logf("received=%d opus_music_packets decoded_seconds=%.2f RMS=%.6f peak=%.6f pause_resume=passed", len(captured), float64(len(pcm))/8/48000, rms, peak)
}

func playbackOpus(packets [][]byte) []byte {
	page := func(packet []byte, sequence uint32, granule uint64, flags byte) []byte {
		header := make([]byte, 27)
		copy(header, "OggS")
		header[5] = flags
		binary.LittleEndian.PutUint64(header[6:], granule)
		binary.LittleEndian.PutUint32(header[14:], 42)
		binary.LittleEndian.PutUint32(header[18:], sequence)
		laces := []byte{}
		for n := len(packet); n >= 255; n -= 255 {
			laces = append(laces, 255)
		}
		laces = append(laces, byte(len(packet)%255))
		header[26] = byte(len(laces))
		data := append(append(header, laces...), packet...)
		var crc uint32
		for _, b := range data {
			crc ^= uint32(b) << 24
			for range 8 {
				if crc&0x80000000 != 0 {
					crc = (crc << 1) ^ 0x04c11db7
				} else {
					crc <<= 1
				}
			}
		}
		binary.LittleEndian.PutUint32(data[22:], crc)
		return data
	}
	out := page(append([]byte("OpusHead"), 1, 2, 56, 1, 128, 187, 0, 0, 0, 0, 0), 0, 0, 2)
	out = append(out, page(append([]byte("OpusTags"), make([]byte, 8)...), 1, 0, 0)...)
	for i, p := range packets {
		var flags byte
		if i == len(packets)-1 {
			flags = 4
		}
		out = append(out, page(p, uint32(i+2), uint64((i+1)*960), flags)...)
	}
	return out
}

func testLiveChatCommands(t *testing.T, ctx context.Context, call func(string, string, any, any) error, receiver *ts.Client, botID, botUID string, channel uint64, groups string, occupied <-chan struct{}) {
	t.Helper()
	var original struct {
		Policy chatPolicy `json:"policy"`
	}
	path := "/bots/" + botID + "/chat-permissions"
	if e := call("GET", path, nil, &original); e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := call("PUT", path, original.Policy, nil); e != nil {
			t.Error("restore chat policy", e)
		}
	}()
	replies := make(chan string, 16)
	receiver.OnTextMessage(func(msg ts.TextMessage) {
		if msg.TargetMode == 1 && msg.InvokerUID == botUID {
			select {
			case replies <- msg.Message:
			default:
			}
		}
	})
	send := func(command, want string) {
		t.Helper()
		// Respect the unchanged TS guest anti-flood budget while checking command behavior.
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatal(ctx.Err())
		case <-occupied:
			timer.Stop()
			t.Fatal("listener joined; chat test stopped")
		case <-timer.C:
		}
		if e := receiver.SendTextMessage(2, channel, command); e != nil {
			t.Fatalf("send %s: %v", command, e)
		}
		timeout := time.NewTimer(40 * time.Second)
		defer timeout.Stop()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-occupied:
			t.Fatal("listener joined; chat test stopped")
		case <-timeout.C:
			t.Fatal("chat response timeout", command)
		case reply := <-replies:
			if !strings.Contains(reply, want) {
				t.Fatalf("%s: unexpected response %q", command, reply)
			}
		}
	}
	policy := chatPolicy{RequestGroups: []string{}, ControlGroups: []string{}}
	if e := call("PUT", path, policy, nil); e != nil {
		t.Fatal(e)
	}
	send("!帮助", "点歌台指令")
	send("!音量 20", "没有此频道")
	// Prepare a real song while paused: verifies chat-to-queue without another audio test.
	if e := call("POST", "/bots/"+botID+"/playback", music.PlaybackCommand{Action: "pause"}, nil); e != nil {
		t.Fatal(e)
	}
	policy.AllMembersCanRequest = true
	if e := call("PUT", path, policy, nil); e != nil {
		t.Fatal(e)
	}
	send("!点歌 酷我 晴天", "已加入队列")
	send("!暂停", "没有此频道")
	policy.ControlGroups = strings.Split(groups, ",")
	if e := call("PUT", path, policy, nil); e != nil {
		t.Fatal(e)
	}
	send("!音量 25", "已执行")
	send("!顺序 随机", "已执行")
	send("!队列", "当前：")
	var status struct {
		Playback music.Playback `json:"playback"`
	}
	if e := call("GET", "/bots/"+botID+"/playback", nil, &status); e != nil {
		t.Fatal(e)
	}
	if status.Playback.Volume != 25 || status.Playback.Mode != "shuffle" || !status.Playback.Paused || status.Playback.PositionMS != 0 {
		t.Fatal("chat control state mismatch", status.Playback)
	}
	send("!停止", "已执行")
	if e := call("POST", "/bots/"+botID+"/playback", music.PlaybackCommand{Action: "pause"}, nil); e != nil {
		t.Fatal(e)
	}
	send("!歌单 https://www.kuwo.cn/playlist_detail/2959147566", "共 273 首")
	if e := call("GET", "/bots/"+botID+"/playback", nil, &status); e != nil {
		t.Fatal(e)
	}
	count := status.Playback.Total
	if status.Playback.Current != nil {
		count++
	}
	if count != 273 {
		t.Fatal("incomplete chat playlist", count)
	}
	send("!停止", "已执行")
	policy.ControlGroups = nil
	if e := call("PUT", path, policy, nil); e != nil {
		t.Fatal(e)
	}
	send("!音量 80", "没有此频道")
	if e := call("GET", "/bots/"+botID+"/playback", nil, &status); e != nil {
		t.Fatal(e)
	}
	if status.Playback.Volume != 25 || status.Playback.Total != 0 || status.Playback.Current != nil {
		t.Fatal("revocation or stop failed", status.Playback)
	}
	t.Log("native_channel_chat: help, permission denial, real search enqueue, group grant, volume, mode, queue, complete 273-track playlist, stop, immediate revocation passed; original policy restored")
}
