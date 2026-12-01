package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"ts-aio/internal/toolpath"
)

func sineWAV(t *testing.T, seconds int, frequencies ...float64) string {
	if len(frequencies) == 0 {
		frequencies = []float64{440, 880}
	}
	t.Helper()
	data := make([]byte, seconds*SampleRate*4)
	for i := range seconds * SampleRate {
		for ch, freq := range frequencies {
			v := int16(9000 * math.Sin(2*math.Pi*freq*float64(i)/SampleRate))
			binary.LittleEndian.PutUint16(data[(i*2+ch)*2:], uint16(v))
		}
	}
	var wave bytes.Buffer
	wave.WriteString("RIFF")
	_ = binary.Write(&wave, binary.LittleEndian, uint32(36+len(data)))
	wave.WriteString("WAVEfmt ")
	_ = binary.Write(&wave, binary.LittleEndian, uint32(16))
	for _, n := range []uint16{1, 2} {
		_ = binary.Write(&wave, binary.LittleEndian, n)
	}
	for _, n := range []uint32{SampleRate, SampleRate * 4} {
		_ = binary.Write(&wave, binary.LittleEndian, n)
	}
	for _, n := range []uint16{4, 16} {
		_ = binary.Write(&wave, binary.LittleEndian, n)
	}
	wave.WriteString("data")
	_ = binary.Write(&wave, binary.LittleEndian, uint32(len(data)))
	wave.Write(data)
	path := filepath.Join(t.TempDir(), "stereo.wav")
	if err := os.WriteFile(path, wave.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func opusFile(packets [][]byte) []byte {
	head := append([]byte("OpusHead"), 1, 2, 56, 1, 128, 187, 0, 0, 0, 0, 0) // 312 preskip, 48k stereo
	out := oggPage(head, 0, 0, 2)
	out = append(out, oggPage(append([]byte("OpusTags"), make([]byte, 8)...), 1, 0, 0)...)
	for i, p := range packets {
		var flags byte
		if i == len(packets)-1 {
			flags = 4
		}
		out = append(out, oggPage(p, uint32(i+2), uint64((i+1)*FrameSamples), flags)...)
	}
	return out
}

func TestAudioRoundTrip(t *testing.T) {
	if toolpath.Find("ffmpeg") == "" {
		t.Skip("FFmpeg integration check requires ffmpeg")
	}
	control, _ := NewControl(100)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var packets [][]byte
	var timestamps []time.Time
	stats, err := Play(ctx, sineWAV(t, 2), control, Options{}, func(p []byte) error {
		packets = append(packets, p)
		timestamps = append(timestamps, time.Now())
		if len(packets) == 20 {
			control.Pause(true)
			time.AfterFunc(150*time.Millisecond, func() { control.Pause(false) })
		}
		if len(packets) == 40 {
			_ = control.SetVolume(25)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("play: %v; stats: %+v", err, stats)
	}
	if len(packets) != 101 {
		t.Fatalf("2 seconds must yield 100 + 1 flush packets, got %d", len(packets))
	}
	if stats.ClippedSamples != 0 {
		t.Fatalf("unexpected clipping: %+v", stats)
	}
	if timestamps[20].Sub(timestamps[19]) < 140*time.Millisecond {
		t.Fatal("pause was ignored")
	}
	if elapsed := timestamps[100].Sub(timestamps[0]); elapsed < 2100*time.Millisecond {
		t.Fatalf("packets sent too fast: %s", elapsed)
	}
	cmd := exec.CommandContext(ctx, toolpath.Find("ffmpeg"), "-hide_banner", "-loglevel", "error", "-threads", "1", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	cmd.Stdin = bytes.NewReader(opusFile(packets))
	decoded, err := cmd.Output()
	if err != nil {
		t.Fatalf("independent FFmpeg packet decode: %v", err)
	}
	// Decode verifies the actual codec payload, not just container labels. Left
	// and right have different frequencies; downmixing or swapped channels fail.
	energy := func(channel int, freq float64, first, last int) float64 {
		var re, im float64
		for i := first; i < last; i++ {
			x := float64(int16(binary.LittleEndian.Uint16(decoded[(i*2+channel)*2:])))
			re += x * math.Cos(2*math.Pi*freq*float64(i)/SampleRate)
			im += x * math.Sin(2*math.Pi*freq*float64(i)/SampleRate)
		}
		return math.Hypot(re, im) / float64(last-first)
	}
	for ch, freq := range []float64{440, 880} {
		early := energy(ch, freq, 4800, 14400)
		late := energy(ch, freq, 60000, 72000)
		wrong := energy(ch, 1320-freq, 4800, 14400)
		if early < 3500 || wrong > early/30 {
			t.Fatalf("stereo channel %d corrupted: %.1f vs %.1f", ch, early, wrong)
		}
		if ratio := late / early; ratio < .23 || ratio > .27 {
			t.Fatalf("volume gain not applied: channel %d, ratio %.3f", ch, ratio)
		}
	}
	t.Logf("verified 48k stereo, 20ms Opus, pause and 100→25 volume: %+v", stats)
}

func TestCancelAndInvalidAudio(t *testing.T) {
	if toolpath.Find("ffmpeg") == "" {
		t.Skip("requires ffmpeg")
	}
	control, _ := NewControl(50)
	control.Pause(true)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := Play(ctx, sineWAV(t, 2), control, Options{}, func([]byte) error { t.Error("sent while paused"); return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected cancellation: %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("process shutdown stalled")
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	bad := filepath.Join(t.TempDir(), "bad.mp3")
	_ = os.WriteFile(bad, []byte("not audio"), 0600)
	_, err = Play(ctx2, bad, control, Options{}, func([]byte) error { return nil })
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bad file did not fail promptly: %v", err)
	}
	control.Pause(false)
	sendErr := errors.New("transport disconnected")
	_, err = Play(ctx2, sineWAV(t, 2), control, Options{}, func([]byte) error { return sendErr })
	if !errors.Is(err, sendErr) {
		t.Fatalf("lost send failure: %v", err)
	}
}

func TestLoudness(t *testing.T) {
	measured, err := parseLoudness(`Summary:
 Integrated loudness:
 I: -25.0 LUFS
 True peak:
 Peak: -2.0 dBFS`, -16, -1.5)
	if err != nil || measured.GainDB != .5 || !measured.PeakLimited {
		t.Fatalf("true peak limit: %+v %v", measured, err)
	}
	silent, err := parseLoudness(`Summary:
 I: -70.0 LUFS
 True peak:
 Peak: -inf dBFS`, -16, -1.5)
	if err != nil || !silent.Silent || silent.GainDB != 0 {
		t.Fatalf("silence: %+v %v", silent, err)
	}
	if _, err := parseLoudness(`Summary:
 I: NaN LUFS
 True peak:
 Peak: 0 dBFS`, -16, -1.5); err == nil {
		t.Fatal("accepted NaN")
	}
	if toolpath.Find("ffmpeg") == "" {
		t.Skip("requires ffmpeg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	measured, err = Analyze(ctx, "", sineWAV(t, 2), -16, -1.5)
	if err != nil {
		t.Fatal(err)
	}
	if measured.Silent || measured.IntegratedLUFS > -9 || measured.IntegratedLUFS < -16 || math.Abs(measured.TruePeakDB - -11.22) > .3 {
		t.Fatalf("unexpected real measurements: %+v", measured)
	}
	if measured.DurationMS != 2000 {
		t.Fatalf("wrong decoded duration: %+v", measured)
	}
	t.Logf("real FFmpeg loudness analysis: %+v", measured)
}

func TestOpusBoundaries(t *testing.T) {
	for _, p := range [][]byte{nil, {0xF8 | 3}, {0xF0}, {0xF8 | 3, 0}} {
		if is20msOpus(p) {
			t.Fatalf("bad duration accepted: %x", p)
		}
	}
	good := opusFile([][]byte{{0xFC, 1, 2, 3}})
	var count int
	if err := opusPackets(bytes.NewReader(good), func([]byte) error { count++; return nil }); err != nil || count != 1 {
		t.Fatalf("valid packet: %v %d", err, count)
	}
	corrupt := bytes.Clone(good)
	corrupt[len(corrupt)-1] ^= 1
	for _, p := range [][]byte{corrupt, good[:len(good)-1], good[:15], append(bytes.Clone(good), good...)} {
		if err := opusPackets(bytes.NewReader(p), func([]byte) error { return nil }); err == nil {
			t.Fatal("malformed stream accepted")
		}
	}
	c, _ := NewControl(50)
	for _, v := range []float64{-1, 101, math.NaN(), math.Inf(1)} {
		if c.SetVolume(v) == nil {
			t.Fatal("invalid volume accepted")
		}
	}
}
