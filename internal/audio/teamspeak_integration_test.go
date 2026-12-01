package audio

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
	"github.com/honeybbq/teamspeak-go/commands"
	"github.com/honeybbq/teamspeak-go/crypto"
)

// snapshotLog records only public channel/client IDs from the protocol's initial
// state. It deliberately discards handshake keys, UIDs, passwords and chat text.
type snapshotLog struct {
	mu   sync.Mutex
	rows []map[string]string
}

func (s *snapshotLog) Enabled(context.Context, slog.Level) bool { return true }
func (s *snapshotLog) WithAttrs([]slog.Attr) slog.Handler       { return s }
func (s *snapshotLog) WithGroup(string) slog.Handler            { return s }
func (s *snapshotLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "processing command" {
		return nil
	}
	var name string
	var params map[string]string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "name" {
			name = a.Value.String()
		}
		if a.Key == "params" {
			params, _ = a.Value.Any().(map[string]string)
		}
		return true
	})
	switch name {
	case "initserver", "channellist", "channellistfinished", "clientlist", "notifycliententerview", "notifyclientleftview", "notifyclientmoved":
	default:
		return nil
	}
	row := map[string]string{"command": name}
	for _, key := range []string{"cid", "ctid", "clid", "aclid", "channel_name", "channel_codec", "client_type"} {
		if v, ok := params[key]; ok {
			row[key] = v
		}
	}
	s.mu.Lock()
	s.rows = append(s.rows, row)
	s.mu.Unlock()
	return nil
}

func (s *snapshotLog) hasOther(channel string, allowed map[string]bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	members := map[string]string{}
	finished := false
	for _, r := range s.rows {
		switch r["command"] {
		case "channellistfinished":
			finished = true
		case "notifycliententerview", "notifyclientmoved":
			members[r["clid"]] = r["ctid"]
		case "notifyclientleftview":
			delete(members, r["clid"])
		}
	}
	if !finished {
		return true
	}
	for id := range allowed {
		if members[id] != channel {
			return true
		}
	}
	for id, cid := range members {
		if cid == channel && !allowed[id] {
			return true
		}
	}
	return false
}

func TestTeamSpeakSnapshot(t *testing.T) {
	address := os.Getenv("TSAIO_TEST_TS_ADDRESS")
	if address == "" {
		t.Skip("live TS opt-in required")
	}
	id, err := crypto.GenerateIdentity(8)
	if err != nil {
		t.Fatal(err)
	}
	state := &snapshotLog{}
	c := ts.NewClient(id, address, "TS-AIO Channel Check", ts.WithLogger(slog.New(state)))
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Disconnect()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	info, e := c.GetClientInfo(c.ClientID())
	state.mu.Lock()
	rows := append([]map[string]string(nil), state.rows...)
	state.mu.Unlock()
	out, _ := json.Marshal(map[string]any{"self": c.ClientID(), "own_channel": info["cid"], "clientinfo_error": fmt.Sprint(e), "initial_state": rows})
	t.Log(string(out))
}

// Explicit opt-in: create a temporary channel, or use a verified unoccupied
// existing channel when TSAIO_TEST_EXISTING_CHANNEL is explicitly set. Join two
// test identities, monitor membership on every frame, send a generated tone,
// and disconnect. No audio is sent if the channel cannot be verified.
func TestTeamSpeakAudio(t *testing.T) {
	address := os.Getenv("TSAIO_TEST_TS_ADDRESS")
	if address == "" {
		t.Skip("set TSAIO_TEST_TS_ADDRESS for an authorized live audio test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	connect := func(name string, opts ...ts.ClientOption) *ts.Client {
		id, err := crypto.GenerateIdentity(8)
		if err != nil {
			t.Fatal(err)
		}
		opts = append([]ts.ClientOption{ts.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))}, opts...)
		c := ts.NewClient(id, address, name, opts...)
		if err := c.Connect(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Disconnect() })
		if err := c.WaitConnected(ctx); err != nil {
			t.Fatal(err)
		}
		return c
	}
	state := &snapshotLog{}
	sender := connect("TS-AIO Test Sender", ts.WithLogger(slog.New(state)))
	suffix := make([]byte, 8)
	_, _ = rand.Read(suffix)
	name := "TS-AIO Test " + hex.EncodeToString(suffix)
	password := hex.EncodeToString(suffix) + hex.EncodeToString(suffix)
	existing := os.Getenv("TSAIO_TEST_EXISTING_CHANNEL")
	var err error
	if existing == "" {
		_, err = sender.ExecCommandWithResponse(commands.BuildCommand("channelcreate", map[string]string{
			"channel_name": name, "channel_password": password, "channel_codec": "5", "channel_codec_quality": "10",
			"channel_flag_permanent": "0", "channel_flag_semi_permanent": "0",
		}), 8*time.Second)
		if err != nil {
			t.Fatalf("isolated temporary channel creation denied; no audio sent: %v", err)
		}
	} else {
		cid, e := strconv.ParseUint(existing, 10, 64)
		if e != nil || cid == 0 {
			t.Fatal("invalid existing channel ID")
		}
		info, e := sender.GetClientInfo(sender.ClientID())
		if e != nil {
			t.Fatal(e)
		}
		if info["cid"] != existing {
			if e := sender.ClientMove(sender.ClientID(), cid, ""); e != nil {
				t.Fatal(e)
			}
		}
		channel, e := sender.ExecCommandWithResponse("channelinfo cid="+existing, 5*time.Second)
		if e != nil || len(channel) != 1 {
			t.Fatalf("read existing channel: %v", e)
		}
		name, password = channel[0]["channel_name"], ""
		if state.hasOther(existing, map[string]bool{fmt.Sprint(sender.ClientID()): true}) {
			t.Fatal("channel is occupied; no test audio sent")
		}
	}
	var mu sync.Mutex
	var received [][]byte
	var wrongCodec int
	receiver := connect("TS-AIO Test Receiver", ts.WithDefaultChannel(name), ts.WithDefaultChannelPassword(password), ts.WithVoiceHandler(func(packet ts.VoicePacket) {
		if packet.ClientID != sender.ClientID() || len(packet.Data) == 0 {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if packet.Codec != MusicCodec {
			wrongCodec++
		}
		received = append(received, packet.Data)
	}))
	// Independently verify both identities joined the created channel before
	// sending anything. Existing channels require explicit opt-in and occupancy checks.
	var channelID string
	for _, c := range []*ts.Client{sender, receiver} {
		info, e := c.GetClientInfo(c.ClientID())
		if e != nil {
			t.Fatalf("verify test channel membership: %v", e)
		}
		channelID = info["cid"]
		channel, e := c.ExecCommandWithResponse("channelinfo cid="+info["cid"], 5*time.Second)
		if e != nil || len(channel) != 1 || channel[0]["channel_name"] != name {
			t.Fatalf("test channel verification failed: %v", e)
		}
	}
	control, _ := NewControl(50)
	allowed := map[string]bool{fmt.Sprint(sender.ClientID()): true, fmt.Sprint(receiver.ClientID()): true}
	var sent [][]byte
	send := func(p []byte) error {
		if state.hasOther(channelID, allowed) {
			return errors.New("someone entered the channel; test stopped")
		}
		sent = append(sent, p)
		return sender.SendVoiceEncrypted(p, MusicCodec)
	}
	var stats Stats
	scenario := "single verified unoccupied channel, 2-second synthetic stereo tone"
	if os.Getenv("TSAIO_TEST_CROSSFADE") == "1" {
		scenario = "single verified unoccupied channel, two 2-second stereo tones with a 1-second crossfade"
		first := SequenceTrack{ID: "first", Path: sineWAV(t, 2), DurationMS: 2000}
		second := SequenceTrack{ID: "second", Path: sineWAV(t, 2, 660, 1320), DurationMS: 2000}
		used := false
		stats, err = PlaySequence(ctx, first, control, Options{Crossfade: func() time.Duration { return time.Second }}, func(context.Context) (*SequenceTrack, error) {
			if used {
				return nil, nil
			}
			used = true
			return &second, nil
		}, func(packet []byte, _ Position) error { return send(packet) })
		if err == nil && stats.Packets != 151 {
			t.Fatalf("crossfade must send 150 + 1 flush packets, got %d", stats.Packets)
		}
	} else {
		stats, err = Play(ctx, sineWAV(t, 2), control, Options{}, send)
	}

	if err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(200 * time.Millisecond)
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-timer.C:
	}
	mu.Lock()
	packets := append([][]byte(nil), received...)
	codecErrors := wrongCodec
	mu.Unlock()
	if codecErrors != 0 || len(packets) != int(stats.Packets) {
		t.Fatalf("sent %d, received %d, codec errors %d", stats.Packets, len(packets), codecErrors)
	}
	for i := range sent {
		if !bytes.Equal(sent[i], packets[i]) {
			t.Fatalf("received payload differs at packet %d", i)
		}
	}
	if path := os.Getenv("TSAIO_TEST_AUDIO_ARTIFACT"); path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, opusFile(packets), 0600); err != nil {
			t.Fatal(err)
		}
		result, _ := json.MarshalIndent(map[string]any{"timestamp": time.Now().UTC(), "sent": stats, "received_packets": len(packets), "codec": 5, "encrypted_sender": true, "scope": scenario + "; not long-run or Windows acceptance"}, "", "  ")
		if err := os.WriteFile(path+".json", result, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Log(fmt.Sprintf("TS UDP round trip: %d sent, %d received, encrypted Opus Music", stats.Packets, len(packets)))
}
