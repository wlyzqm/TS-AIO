package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"testing"
	"time"
	"ts-aio/internal/toolpath"
)

func TestContinuousSequenceCrossfade(t *testing.T) {
	ffmpeg := toolpath.Find("ffmpeg")
	if ffmpeg == "" {
		t.Skip("requires FFmpeg")
	}
	first := SequenceTrack{ID: "first", Path: sineWAV(t, 2), DurationMS: 2000}
	second := SequenceTrack{ID: "second", Path: sineWAV(t, 2, 660, 1320), DurationMS: 2000}
	for _, fade := range []time.Duration{0, time.Second} {
		t.Run(fade.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			control, _ := NewControl(100)
			var packets [][]byte
			var positions []Position
			var times []time.Time
			choices := 0
			stats, err := PlaySequence(ctx, first, control, Options{FFmpeg: ffmpeg, Crossfade: func() time.Duration { return fade }}, func(context.Context) (*SequenceTrack, error) {
				choices++
				if choices == 1 {
					return &second, nil
				}
				return nil, nil
			}, func(packet []byte, position Position) error {
				packets = append(packets, packet)
				positions = append(positions, position)
				times = append(times, time.Now())
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			expected := 201 - int(fade/FrameDuration)
			if len(packets) != expected || stats.ClippedSamples != 0 {
				t.Fatal("gap, extra encoder flush, or clipping", len(packets), stats)
			}
			change := -1
			for i, p := range positions {
				if p.TrackID == second.ID {
					change = i
					break
				}
			}
			if change != 100-int(fade/FrameDuration) || positions[change].PositionMS != 20 || positions[len(positions)-1].PositionMS != 2000 {
				t.Fatal("playout position did not follow transition", change, positions[change], positions[len(positions)-1])
			}
			maxGap := time.Duration(0)
			for i := 1; i < len(times); i++ {
				maxGap = max(maxGap, times[i].Sub(times[i-1]))
			}
			if maxGap > 100*time.Millisecond {
				t.Fatal("audible packet stall", maxGap)
			}
			cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-threads", "1", "-i", "pipe:0", "-f", "s16le", "pipe:1")
			cmd.Stdin = bytes.NewReader(opusFile(packets))
			decoded, err := cmd.Output()
			if err != nil {
				t.Fatal("continuous Opus stream failed to decode", err)
			}
			energy := func(channel int, freq float64, start, end float64) float64 {
				var re, im float64
				first, last := int(start*SampleRate), int(end*SampleRate)
				for i := first; i < last; i++ {
					value := float64(int16(binary.LittleEndian.Uint16(decoded[(i*2+channel)*2:])))
					re += value * math.Cos(2*math.Pi*freq*float64(i)/SampleRate)
					im += value * math.Sin(2*math.Pi*freq*float64(i)/SampleRate)
				}
				return math.Hypot(re, im) / float64(last-first)
			}
			for ch, frequencies := range [][2]float64{{440, 660}, {880, 1320}} {
				baseline := energy(ch, frequencies[0], .2, .4)
				if baseline < 3500 {
					t.Fatal("missing first track", ch, baseline)
				}
				if fade > 0 {
					aEarly, bEarly := energy(ch, frequencies[0], 1.15, 1.25)/baseline, energy(ch, frequencies[1], 1.15, 1.25)/baseline
					aLate, bLate := energy(ch, frequencies[0], 1.75, 1.85)/baseline, energy(ch, frequencies[1], 1.75, 1.85)/baseline
					if aEarly < .65 || aEarly > .9 || bEarly < .1 || bEarly > .35 || aLate < .1 || aLate > .35 || bLate < .65 || bLate > .9 {
						t.Fatalf("not a real complementary crossfade: ch=%d early=%.3f/%.3f late=%.3f/%.3f", ch, aEarly, bEarly, aLate, bLate)
					}
				}
				// The final half-second must contain only the incoming stereo source.
				end := float64(4*time.Second-fade) / float64(time.Second)
				if energy(ch, frequencies[1], end-.5, end-.3) < baseline*.9 || energy(ch, frequencies[0], end-.5, end-.3) > baseline*.04 {
					t.Fatal("incoming track was lost or old tail persisted", ch)
				}
			}
			t.Logf("crossfade=%s packets=%d switch_frame=%d max_gap=%s clipped=%d", fade, len(packets), change, maxGap, stats.ClippedSamples)
		})
	}
}

func TestSequenceCancelDuringOverlap(t *testing.T) {
	if toolpath.Find("ffmpeg") == "" {
		t.Skip("requires FFmpeg")
	}
	first := SequenceTrack{ID: "a", Path: sineWAV(t, 2), DurationMS: 2000}
	second := SequenceTrack{ID: "b", Path: sineWAV(t, 2), DurationMS: 2000}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	control, _ := NewControl(50)
	var canceledAt time.Time
	_, err := PlaySequence(ctx, first, control, Options{Crossfade: func() time.Duration { return time.Second }}, func(context.Context) (*SequenceTrack, error) { return &second, nil }, func(_ []byte, p Position) error {
		if p.TrackID == "b" && p.PositionMS >= 200 {
			control.Pause(true)
			canceledAt = time.Now()
			cancel()
		}
		return nil
	})
	if canceledAt.IsZero() || !errors.Is(err, context.Canceled) || time.Since(canceledAt) > time.Second {
		t.Fatal("overlap cancellation failed to reap workers and decoders", err)
	}
}

func TestMaximumCrossfadePCMBuffer(t *testing.T) {
	ffmpeg := toolpath.Find("ffmpeg")
	if ffmpeg == "" {
		t.Skip("requires FFmpeg")
	}
	first := SequenceTrack{ID: "first", Path: sineWAV(t, 30), DurationMS: 30000}
	second := SequenceTrack{ID: "second", Path: sineWAV(t, 30, 660, 1320), DurationMS: 30000}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	used := false
	frames, mixed := 0, 0
	err := sequencePCM(ctx, first, Options{FFmpeg: ffmpeg, Crossfade: func() time.Duration { return MaxCrossfade }}, func(context.Context) (*SequenceTrack, error) {
		if used {
			return nil, nil
		}
		used = true
		return &second, nil
	}, func(frame pcmFrame) error {
		if frame.mix != nil {
			if frames < 900 || frames >= 1500 {
				t.Fatal("overlap outside the last 12 seconds", frames)
			}
			mixed++
		}
		frames++
		return nil
	})
	if err != nil || frames != 2400 || mixed != 600 {
		t.Fatal("maximum crossfade length", frames, mixed, err)
	}
	t.Log("two 30-second tracks; exactly 600 mixed frames and 2400 total frames; maximum 12-second head/tail exercised")
}

func TestStreamInput(t *testing.T) {
	file, e := os.Open(sineWAV(t, 1))
	if e != nil {
		t.Fatal(e)
	}
	defer file.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	control, _ := NewControl(50)
	stats, e := PlaySequence(ctx, SequenceTrack{ID: "live", Input: file}, control, Options{FFmpeg: toolpath.Find("ffmpeg")}, nil, func(packet []byte, p Position) error { return nil })
	if e != nil || stats.Packets < 45 || stats.AudioMS < 900 {
		t.Fatal(stats, e)
	}
}

func TestSequenceSeekOffset(t *testing.T) {
	ffmpeg := toolpath.Find("ffmpeg")
	if ffmpeg == "" {
		t.Skip("requires FFmpeg")
	}
	source := SequenceTrack{ID: "seek", Path: sineWAV(t, 2), DurationMS: 2000, StartMS: 1000}
	var first, last int64
	err := sequencePCM(context.Background(), source, Options{FFmpeg: ffmpeg}, nil, func(frame pcmFrame) error {
		if first == 0 {
			first = frame.position.PositionMS
		}
		last = frame.position.PositionMS
		return nil
	})
	if err != nil || first != 1020 || last != 2000 {
		t.Fatal("decoder did not seek exactly", first, last, err)
	}
}
