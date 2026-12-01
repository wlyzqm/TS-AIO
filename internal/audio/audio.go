// Package audio decodes local cached media and emits paced stereo Opus packets.
// FFmpeg ships alongside TS-AIO; no sound card, CGo or host audio service is used.
package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"sync"
	"time"
	"ts-aio/internal/toolpath"
)

const (
	SampleRate         = 48000
	FrameSamples       = 960
	FrameBytes         = FrameSamples * 2 * 2
	FrameDuration      = 20 * time.Millisecond
	MusicCodec    byte = 5
)

type Options struct {
	FFmpeg    string
	Bitrate   int
	GainDB    float64              // fixed per-track gain for Play, normally returned by Analyze
	Crossfade func() time.Duration // PlaySequence reads the current 0–12 second setting
}

type Stats struct {
	Packets        int64   `json:"packets"`
	Bytes          int64   `json:"bytes"`
	ClippedSamples int64   `json:"clipped_samples"`
	LateFrames     int64   `json:"late_frames"`
	MaxLateMS      float64 `json:"max_late_ms"`
	AudioMS        int64   `json:"audio_ms"`
	ElapsedMS      int64   `json:"elapsed_ms"`
}

// Play is blocking. send must synchronously hand one packet to the transport;
// cancel ctx to stop a track and wait for Play to reap both FFmpeg children.
// source must be a local regular cached file, never a user-provided URL or pipe.
func Play(ctx context.Context, source string, control *Control, opts Options, send func([]byte) error) (Stats, error) {
	if send == nil {
		return Stats{}, errors.New("audio packet sender is required")
	}
	return PlaySequence(ctx, SequenceTrack{Path: source, GainDB: opts.GainDB}, control, opts, nil, func(packet []byte, _ Position) error { return send(packet) })
}

// PlaySequence keeps one Opus encoder alive across prepared local tracks.
// next returns only a ready local file, or nil to finish; it must honor ctx.
// Position accompanies the packet actually handed to the transport. The next
// track becomes audible at the start of an overlap, so its position starts then.
func PlaySequence(ctx context.Context, first SequenceTrack, control *Control, opts Options, nextTrack func(context.Context) (*SequenceTrack, error), send func([]byte, Position) error) (stats Stats, err error) {
	started := time.Now()
	defer func() { stats.ElapsedMS = time.Since(started).Milliseconds() }()
	if control == nil || send == nil {
		return stats, errors.New("audio control and packet sender are required")
	}
	if opts.FFmpeg == "" {
		opts.FFmpeg = toolpath.Find("ffmpeg")
		if opts.FFmpeg == "" {
			return Stats{}, errFFmpegMissing
		}
	}
	if opts.Bitrate == 0 {
		opts.Bitrate = 128000
	}
	if opts.Bitrate < 32000 || opts.Bitrate > 256000 {
		return stats, errors.New("Opus bitrate must be 32000–256000")
	}
	callerContext := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	encoder := exec.CommandContext(ctx, opts.FFmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "1", "-filter_threads", "1", "-f", "s16le", "-ar", "48000", "-ac", "2", "-probesize", "32", "-analyzeduration", "0", "-blocksize", "3840", "-i", "pipe:0",
		"-threads", "1", "-c:a", "libopus", "-application", "audio", "-frame_duration", "20", "-b:a", fmt.Sprint(opts.Bitrate), "-vbr", "off", "-compression_level", "8", "-page_duration", "20000", "-flush_packets", "1", "-f", "opus", "pipe:1")
	var encLog tailLog
	encoder.Stderr = &encLog
	encoded, err := encoder.StdoutPipe()
	if err != nil {
		return stats, err
	}
	defer encoded.Close()
	input, err := encoder.StdinPipe()
	if err != nil {
		return stats, err
	}
	defer input.Close()
	if err = encoder.Start(); err != nil {
		return stats, fmt.Errorf("start encoder: %w", err)
	}
	// A fixed 1-second PCM queue plus at most 8 frames being encoded/sent.
	// Backpressure bounds memory and keeps volume changes close to playout.
	pcm := make(chan pcmFrame, 50)
	positions := make(chan Position, 8)
	permits := make(chan struct{}, 8)
	for range cap(permits) {
		permits <- struct{}{}
	}
	packets := make(chan []byte, 4)
	results := make(chan error, 3)
	var workers sync.WaitGroup
	workers.Add(3)
	var clipped int64 // written by feeder; read only after workers.Wait
	defer func() {
		if err != nil {
			cancel()
		}
		workers.Wait()
		encErr := encoder.Wait()
		stats.ClippedSamples = clipped
		for range 3 {
			if e := <-results; e != nil && !errors.Is(e, context.Canceled) && (err == nil || errors.Is(err, context.Canceled)) {
				err = e
			}
		}
		if err == nil && encErr != nil {
			err = fmt.Errorf("encode: %w: %s", encErr, encLog.String())
		}
		if callerContext.Err() != nil {
			err = callerContext.Err()
		}
	}()
	go func() {
		defer workers.Done()
		defer close(pcm)
		e := sequencePCM(ctx, first, opts, nextTrack, func(frame pcmFrame) error {
			select {
			case pcm <- frame:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		results <- e
		if e != nil {
			cancel()
		}
	}()
	go func() {
		defer workers.Done()
		defer input.Close()
		defer close(positions)
		previous := control.Volume() / 100
		for {
			var frame pcmFrame
			select {
			case <-ctx.Done():
				results <- ctx.Err()
				return
			case f, ok := <-pcm:
				if !ok {
					results <- nil
					return
				}
				frame = f
			}
			select {
			case <-permits:
			case <-ctx.Done():
				results <- ctx.Err()
				return
			}
			if _, e := control.wait(ctx); e != nil {
				results <- e
				return
			}
			target := control.Volume() / 100
			clipped += frame.applyGain(previous, target)
			previous = target
			select {
			case positions <- frame.position:
			case <-ctx.Done():
				results <- ctx.Err()
				return
			}
			if _, e := input.Write(frame.data); e != nil {
				results <- e
				return
			}
		}
	}()
	go func() {
		defer workers.Done()
		defer close(packets)
		e := opusPackets(encoded, func(p []byte) error {
			select {
			case packets <- p:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		results <- e
		if e != nil {
			cancel()
		}
	}()
	var position Position
	next := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		var packet []byte
		select {
		case <-ctx.Done():
			return stats, ctx.Err()
		case p, ok := <-packets:
			if !ok {
				return stats, nil
			}
			packet = p
		}
		waited, e := control.wait(ctx)
		if e != nil {
			return stats, e
		}
		if waited || stats.Packets == 0 {
			next = time.Now()
		}
		if delay := time.Until(next); delay > 0 {
			timer.Reset(delay)
			select {
			case <-ctx.Done():
				return stats, ctx.Err()
			case <-timer.C:
			}
		}
		// Pause may have arrived during the timer. Never drain queued packets in a
		// burst after a pause or a stalled decoder/network send.
		if waited, e = control.wait(ctx); e != nil {
			return stats, e
		} else if waited {
			next = time.Now()
		}
		late := time.Since(next)
		if late > 2*time.Millisecond {
			stats.LateFrames++
		}
		stats.MaxLateMS = max(stats.MaxLateMS, float64(late)/float64(time.Millisecond))
		if late >= FrameDuration {
			next = time.Now()
		}
		select {
		case p, ok := <-positions:
			if ok {
				position = p
			}
		case <-ctx.Done():
			return stats, ctx.Err()
		}
		if e = send(packet, position); e != nil {
			return stats, e
		}
		stats.Packets++
		stats.Bytes += int64(len(packet))
		stats.AudioMS += 20
		select {
		case permits <- struct{}{}:
		default:
		} // encoder can emit one flush frame
		next = next.Add(FrameDuration)
	}
}

func applyGain(pcm []byte, from, to float64) int64 {
	var clipped int64
	for sample := range FrameSamples {
		gain := from + (to-from)*float64(sample+1)/FrameSamples
		for channel := range 2 {
			offset := (sample*2 + channel) * 2
			value := math.Round(float64(int16(binary.LittleEndian.Uint16(pcm[offset:]))) * gain)
			if value > 32767 || value < -32768 {
				clipped++
			}
			value = max(-32768, min(32767, value))
			binary.LittleEndian.PutUint16(pcm[offset:], uint16(int16(value)))
		}
	}
	return clipped
}

// FFmpeg diagnostics are capped; a malformed input cannot fill memory with logs.
type tailLog struct{ data []byte }

func (l *tailLog) Write(p []byte) (int, error) {
	n := len(p)
	if n >= 8192 {
		l.data = append(l.data[:0], p[n-8192:]...)
	} else {
		if len(l.data)+n > 8192 {
			l.data = l.data[len(l.data)+n-8192:]
		}
		l.data = append(l.data, p...)
	}
	return n, nil
}
func (l *tailLog) String() string { return string(l.data) }
