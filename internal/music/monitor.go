package music

import (
	"errors"
	"slices"
)

// Monitor subscribes only to this bot's successfully sent music, never channel
// conversations. Call release when the browser leaves or loses authorization.
func (m *Bots) Monitor(id string, channel int64) (<-chan []byte, func(), error) {
	r, err := m.run(id)
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err = r.checkPlayback(channel); err != nil {
		return nil, nil, err
	}
	// ponytail: four listeners per bot, one second of audio each; raise only
	// after measuring the host's outbound bandwidth and concurrent listeners.
	if len(r.monitors) >= 4 {
		return nil, nil, errors.New("此频道的试听人数已满，请稍后重试")
	}
	if r.monitors == nil {
		r.monitors = make(map[chan []byte]struct{})
	}
	packets := make(chan []byte, 50)
	r.monitors[packets] = struct{}{}
	return packets, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.monitors[packets]; ok {
			delete(r.monitors, packets)
			close(packets)
		}
	}, nil
}

func (r *botRun) monitorPacketLocked(packet []byte) {
	if len(r.monitors) == 0 {
		return
	}
	packet = slices.Clone(packet)
	for listener := range r.monitors {
		select {
		case listener <- packet:
		default:
			// A slow preview must never stall TeamSpeak's voice sender.
			delete(r.monitors, listener)
			close(listener)
		}
	}
}

func (r *botRun) closeMonitorsLocked() {
	for listener := range r.monitors {
		delete(r.monitors, listener)
		close(listener)
	}
}
