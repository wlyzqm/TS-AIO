package music

import (
	"context"
	"errors"
	"fmt"
	ts "github.com/honeybbq/teamspeak-go"
	"github.com/honeybbq/teamspeak-go/crypto"
	"io"
	"net"
	"os"
	"testing"
	"time"
	"ts-aio/internal/audio"
)

func TestBotDuplicateStartAndStopCleanup(t *testing.T) {
	socket, e := net.ListenPacket("udp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer socket.Close()
	identity, e := crypto.GenerateIdentity(8)
	if e != nil {
		t.Fatal(e)
	}
	manager := &Bots{}
	defer manager.Close()
	cfg := BotConfig{ID: "one", VoiceAddress: socket.LocalAddr().String(), Name: "Test", ChannelID: 1, Identity: identity.String()}
	for range 3 {
		if e = manager.Start(cfg); e != nil {
			t.Fatal(e)
		}
		manager.mu.Lock()
		first := manager.runs[cfg.ID]
		manager.mu.Unlock()
		if e = manager.Start(cfg); e != nil {
			t.Fatal(e)
		}
		manager.mu.Lock()
		same := manager.runs[cfg.ID] == first
		manager.mu.Unlock()
		if !same {
			t.Fatal("duplicate start replaced live connection")
		}
		done := make(chan struct{})
		go func() { manager.Stop(cfg.ID); close(done) }()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatal("stop did not cancel pending handshake")
		}
		if manager.Status(cfg.ID).State != "stopped" {
			t.Fatal(manager.Status(cfg.ID))
		}
	}
	manager.Forget(cfg.ID)
	manager.mu.Lock()
	count := len(manager.runs)
	manager.mu.Unlock()
	if count != 0 {
		t.Fatal("deleted runtime retained")
	}
}

func TestBotRetryClassification(t *testing.T) {
	for _, e := range []error{io.EOF, io.ErrClosedPipe, context.DeadlineExceeded, ts.ErrCommandTimeout, &net.OpError{Op: "dial", Net: "udp", Err: errors.New("refused")}} {
		if !retryBotConnection(fmt.Errorf("wrapped: %w", e)) {
			t.Fatal("network error not retried", e)
		}
	}
	for _, e := range []error{context.Canceled, &ts.ServerError{ID: 3329, Message: "banned"}, &ts.ServerError{ID: 520, Message: "password"}, &ts.RemovedError{Reason: 5}, errors.New("channel mismatch")} {
		if retryBotConnection(fmt.Errorf("wrapped: %w", e)) {
			t.Fatal("permanent failure retried", e)
		}
	}
}
func TestLiveBotReconnectAndStop(t *testing.T) {
	address := os.Getenv("TSAIO_TEST_RECOVERY_ADDRESS")
	if address == "" {
		t.Skip("explicit live TS recovery test required")
	}
	identity, e := crypto.GenerateIdentity(8)
	if e != nil {
		t.Fatal(e)
	}
	manager := &Bots{}
	var recoveryTrack *Track
	if raw := os.Getenv("TSAIO_TEST_RECOVERY_TRACK"); raw != "" {
		catalog := NewCatalog()
		ref, e := Identify(raw, "", "")
		if e != nil {
			t.Fatal(e)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		collection, e := catalog.Read(ctx, ref)
		if e != nil || len(collection.Tracks) == 0 {
			t.Fatal("recovery song lookup", e)
		}
		recoveryTrack = &collection.Tracks[0]
		media, e := NewMedia(t.TempDir(), "", func() *Catalog { return catalog })
		if e != nil {
			t.Fatal(e)
		}
		manager.Media = media
		defer media.Close()
	}
	defer manager.Close()
	cfg := BotConfig{ID: "recovery", VoiceAddress: address, Name: "TS-AIO Reconnect Check", ChannelID: 1, Identity: identity.String()}
	if e = manager.Start(cfg); e != nil {
		t.Fatal(e)
	}
	wait := func(state string) BotStatus {
		t.Helper()
		deadline := time.Now().Add(35 * time.Second)
		for time.Now().Before(deadline) {
			s := manager.Status(cfg.ID)
			if s.State == state {
				return s
			}
			if s.State == "failed" {
				t.Fatal(s.Error)
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("state timeout", state, manager.Status(cfg.ID))
		return BotStatus{}
	}
	first := wait("connected")
	// Keep the real song paused throughout: no audio is broadcast by this test.
	tracks := []Track{{Title: "retained one"}, {Title: "retained two"}}
	if recoveryTrack != nil {
		tracks[0] = *recoveryTrack
		if e = manager.Control(cfg.ID, 1, PlaybackCommand{Action: "pause"}); e != nil {
			t.Fatal(e)
		}
	}
	if e = manager.Enqueue(cfg.ID, 1, tracks, "test"); e != nil {
		t.Fatal(e)
	}

	if recoveryTrack != nil {
		deadline := time.Now().Add(3 * time.Minute)
		for {
			p := manager.Playback(cfg.ID, 0)
			if p.Error != "" {
				t.Fatal(p.Error)
			}
			if p.State == "playing" {
				if !p.Paused || p.PositionMS != 0 {
					t.Fatal("paused test broadcast audio")
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("prepare timeout")
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	r, _ := manager.run(cfg.ID)
	r.mu.Lock()
	c := r.client
	r.mu.Unlock()
	if e = c.Disconnect(); e != nil {
		t.Fatal(e)
	}
	pending := wait("reconnecting")
	if pending.RetryAt.IsZero() || manager.Playback(cfg.ID, 0).Total != 2 {
		t.Fatal("retry/queue missing")
	}
	second := wait("connected")
	if second.UID != first.UID || second.ClientID == first.ClientID || func() bool {
		p := manager.Playback(cfg.ID, 0)
		n := p.Total
		if p.Current != nil {
			n++
		}
		return n != 2
	}() {
		t.Fatal("identity or queue changed during recovery", first, second)
	}
	r.mu.Lock()
	c = r.client
	r.mu.Unlock()
	c.Disconnect()
	wait("reconnecting")
	manager.Stop(cfg.ID)
	time.Sleep(6 * time.Second)
	if manager.Status(cfg.ID).State != "stopped" || manager.Playback(cfg.ID, 0).Total != 0 {
		t.Fatal("manual stop left a retry/queue")
	}
	if manager.Media != nil {
		files, _ := os.ReadDir(manager.Media.Directory)
		if len(files) != 0 {
			t.Fatal("recovery media cache leaked")
		}
		t.Log("paused real current song retained across reconnect; no audio sent; cache cleaned")
	}
	t.Log("same identity reconnected; pending queue retained; stop canceled scheduled retry")
}

func TestRecoveryQueueCanBeStoppedWithChannelScope(t *testing.T) {
	control, _ := audio.NewControl(50)
	r := &botRun{recovering: true, config: BotConfig{ChannelID: 1}, status: BotStatus{State: "reconnecting", ChannelID: 1}, control: control, wake: make(chan struct{}, 1), playback: Playback{Queue: []QueueTrack{{ID: "one"}, {ID: "two"}}}}
	m := &Bots{runs: map[string]*botRun{"bot": r}}
	if e := m.Control("bot", 2, PlaybackCommand{Action: "stop"}); e == nil {
		t.Fatal("wrong channel can clear recovery queue")
	}
	if e := m.Control("bot", 1, PlaybackCommand{Action: "remove", TrackID: "one"}); e != nil {
		t.Fatal(e)
	}
	if e := m.Control("bot", 1, PlaybackCommand{Action: "stop"}); e != nil {
		t.Fatal(e)
	}
	if len(r.playback.Queue) != 0 {
		t.Fatal("stop retained recovery queue")
	}
}
