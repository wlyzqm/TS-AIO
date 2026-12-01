package music

import (
	"bytes"
	"testing"
)

func TestMonitorBoundsAndChannelIsolation(t *testing.T) {
	r := &botRun{status: BotStatus{State: "connected", ChannelID: 7}}
	m := &Bots{runs: map[string]*botRun{"bot": r}}
	if _, _, err := m.Monitor("bot", 8); err == nil {
		t.Fatal("wrong channel accepted")
	}
	var listeners []<-chan []byte
	var releases []func()
	for range 4 {
		ch, release, err := m.Monitor("bot", 7)
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, ch)
		releases = append(releases, release)
		defer release()
	}
	if _, _, err := m.Monitor("bot", 7); err == nil {
		t.Fatal("listener bound ignored")
	}
	packet := []byte{0xf8, 0xff, 0xfe}
	r.mu.Lock()
	r.monitorPacketLocked(packet)
	r.mu.Unlock()
	packet[0] = 0
	for _, ch := range listeners {
		if !bytes.Equal(<-ch, []byte{0xf8, 0xff, 0xfe}) {
			t.Fatal("packet mutated")
		}
	}
	// A client that does not read is dropped, not allowed to block TS playback.
	r.mu.Lock()
	for range 51 {
		r.monitorPacketLocked(packet)
	}
	if len(r.monitors) != 0 {
		t.Fatal("slow listeners retained")
	}
	r.mu.Unlock()
	for _, release := range releases {
		release()
		release()
	}
	ch, release, err := m.Monitor("bot", 7)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	r.mu.Lock()
	r.closeMonitorsLocked()
	r.mu.Unlock()
	if _, ok := <-ch; ok {
		t.Fatal("channel move/disconnect did not close preview")
	}
}
