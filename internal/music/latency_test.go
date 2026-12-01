package music

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"ts-aio/internal/audio"
)

// Explicit live source opt-in. No TeamSpeak connection or audible output is used.
func TestLiveFirstPacketLatency(t *testing.T) {
	input := os.Getenv("TSAIO_TEST_LATENCY_SOURCES")
	if input == "" {
		t.Skip("set provider:id references to measure uncached sources")
	}
	for _, value := range strings.Split(input, ",") {
		t.Run(value, func(t *testing.T) {
			parts := strings.SplitN(value, ":", 2)
			if len(parts) != 2 {
				t.Fatal("expected provider:id")
			}
			c := NewCatalog()
			m, err := NewMedia(t.TempDir(), "", func() *Catalog { return c })
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			ref, err := Identify(parts[1], parts[0], "track")
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			collection, err := c.Read(ctx, ref)
			if err != nil || len(collection.Tracks) != 1 {
				t.Fatal("metadata", err)
			}
			metadataMS := time.Since(start).Milliseconds()
			track := collection.Tracks[0]
			start = time.Now()
			path, loudness, actual, err := m.Prepare(ctx, ref, track.DurationMS)
			if err != nil {
				t.Fatal(err)
			}
			defer os.Remove(path)
			prepareMS := time.Since(start).Milliseconds()
			control, _ := audio.NewControl(50)
			stop := errors.New("first packet captured")
			firstMS := int64(0)
			_, err = audio.PlaySequence(ctx, audio.SequenceTrack{ID: "latency", Path: path, GainDB: loudness.GainDB, DurationMS: loudness.DurationMS}, control, audio.Options{}, nil, func(packet []byte, _ audio.Position) error { firstMS = time.Since(start).Milliseconds(); return stop })
			if !errors.Is(err, stop) {
				t.Fatal(err)
			}
			result := map[string]any{"source": value, "title": track.Title, "metadata_ms": metadataMS, "prepare_ms": prepareMS, "first_packet_ms": firstMS, "decoded_ms": loudness.DurationMS, "under_five_seconds": firstMS <= 5000, "actual_source": actual}
			data, _ := json.Marshal(result)
			t.Log(string(data))
		})
	}
}
