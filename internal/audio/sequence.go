package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"time"
)

const MaxCrossfade = 12 * time.Second
const maxFadeFrames = int(MaxCrossfade / FrameDuration)

// SequenceTrack describes one already prepared local file. DurationMS is its
// measured decoded duration, used to leave room for both adjacent transitions.
type SequenceTrack struct {
	ID         string
	Input      io.ReadCloser // Optional live bytes; caller owns cancellation, decoder closes on exit.
	Path       string
	GainDB     float64
	DurationMS int64
	StartMS    int64
}

type Position struct {
	TrackID    string
	PositionMS int64
}

type pcmFrame struct {
	data           []byte
	position       Position
	gain           float64
	mix            []byte
	mixGain        float64
	mixFrom, mixTo float64
}

func (f pcmFrame) applyGain(from, to float64) int64 {
	if f.mix == nil {
		return applyGain(f.data, from*f.gain, to*f.gain)
	}
	var clipped int64
	for sample := range FrameSamples {
		progress := float64(sample+1) / FrameSamples
		volume := from + (to-from)*progress
		blend := f.mixFrom + (f.mixTo-f.mixFrom)*progress
		// Complementary linear weights avoid the peak boost of equal-power mixing.
		// Apply both track gains and user volume before the single saturation step.
		for channel := range 2 {
			offset := (sample*2 + channel) * 2
			a := float64(int16(binary.LittleEndian.Uint16(f.data[offset:])))
			b := float64(int16(binary.LittleEndian.Uint16(f.mix[offset:])))
			value := math.Round((a*f.gain*(1-blend) + b*f.mixGain*blend) * volume)
			if value > 32767 || value < -32768 {
				clipped++
			}
			binary.LittleEndian.PutUint16(f.data[offset:], uint16(int16(max(-32768, min(32767, value)))))
		}
	}
	return clipped
}

type frameRing struct {
	frames      [maxFadeFrames]pcmFrame
	head, count int
}

func (r *frameRing) push(f pcmFrame) { r.frames[(r.head+r.count)%len(r.frames)] = f; r.count++ }
func (r *frameRing) pop() pcmFrame {
	f := r.frames[r.head]
	r.frames[r.head] = pcmFrame{}
	r.head = (r.head + 1) % len(r.frames)
	r.count--
	return f
}

type trackDecoder struct {
	command       *exec.Cmd
	cancel        context.CancelFunc
	output        io.ReadCloser
	log           tailLog
	track         SequenceTrack
	frames        int64
	ended, closed bool
}

func openTrack(ctx context.Context, ffmpeg string, track SequenceTrack) (*trackDecoder, error) {
	if math.IsNaN(track.GainDB) || math.IsInf(track.GainDB, 0) || track.GainDB < -100 || track.GainDB > 60 {
		return nil, errors.New("track gain must be finite and between -100 and 60 dB")
	}
	if track.StartMS < 0 || (track.StartMS > 0 && (track.Input != nil || track.DurationMS <= track.StartMS)) {
		return nil, errors.New("invalid track seek position")
	}
	var err error
	if track.Input == nil {
		info, e := os.Stat(track.Path)
		if e != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("audio source must be a local regular file: %s", track.Path)
		}
	} else {
		track.Path = "pipe:0"
	}
	work, cancel := context.WithCancel(ctx)
	d := &trackDecoder{cancel: cancel, track: track}
	protocols := "file,pipe"
	if track.Input != nil {
		protocols = "pipe"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "1", "-filter_threads", "1", "-protocol_whitelist", protocols}
	if track.StartMS > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", float64(track.StartMS)/1000))
	}
	args = append(args, "-i", track.Path,
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-threads", "1", "-ac", "2", "-ar", "48000", "-f", "s16le", "pipe:1")
	d.command = exec.CommandContext(work, ffmpeg, args...)
	if track.Input != nil {
		d.command.Stdin = track.Input
		d.command.Cancel = func() error { track.Input.Close(); return d.command.Process.Kill() }
	}
	d.command.Stderr = &d.log
	d.output, err = d.command.StdoutPipe()
	if err == nil {
		err = d.command.Start()
	}
	if err != nil {
		cancel()
		if d.output != nil {
			d.output.Close()
		}
		return nil, fmt.Errorf("start decoder: %w", err)
	}
	return d, nil
}
func (d *trackDecoder) close(abort bool) error {
	if d == nil || d.closed {
		return nil
	}
	d.closed = true
	if abort {
		d.cancel()
	}
	d.output.Close()
	if d.track.Input != nil {
		d.track.Input.Close()
	}
	err := d.command.Wait()
	d.cancel()
	if err != nil {
		return fmt.Errorf("decode: %w: %s", err, d.log.String())
	}
	return nil
}
func (d *trackDecoder) read() (*pcmFrame, error) {
	if d.ended {
		return nil, nil
	}
	data := make([]byte, FrameBytes)
	n, err := io.ReadFull(d.output, data)
	if n%4 != 0 {
		return nil, errors.New("unaligned stereo PCM tail")
	}
	if err != nil {
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		d.ended = true
	}
	if n == 0 {
		return nil, nil
	}
	d.frames++
	return &pcmFrame{data: data, gain: math.Pow(10, d.track.GainDB/20), position: Position{TrackID: d.track.ID, PositionMS: d.track.StartMS + d.frames*20}}, nil
}

func sequencePCM(ctx context.Context, first SequenceTrack, opts Options, next func(context.Context) (*SequenceTrack, error), emit func(pcmFrame) error) error {
	decoder, err := openTrack(ctx, opts.FFmpeg, first)
	if err != nil {
		return err
	}
	defer func() { _ = decoder.close(true) }()
	var tail frameRing
	fadeFrames := func() (int, error) {
		if opts.Crossfade == nil {
			return 0, nil
		}
		duration := opts.Crossfade()
		if duration < 0 || duration > MaxCrossfade {
			return 0, errors.New("crossfade must be between 0 and 12 seconds")
		}
		return int(duration / FrameDuration), nil
	}
	flush := func(leave int) error {
		for tail.count > leave {
			if e := emit(tail.pop()); e != nil {
				return e
			}
		}
		return nil
	}
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		frame, e := decoder.read()
		if e != nil {
			return e
		}
		fade, e := fadeFrames()
		if e != nil {
			return e
		}
		if frame != nil {
			hold := min(fade, int(max(0, decoder.track.DurationMS-decoder.track.StartMS)/40))
			if tail.count == maxFadeFrames {
				if e = emit(tail.pop()); e != nil {
					return e
				}
			}
			tail.push(*frame)
			if e = flush(hold); e != nil {
				return e
			}
			continue
		}
		if e = decoder.close(false); e != nil {
			return e
		}
		var incoming *SequenceTrack
		if next != nil {
			incoming, e = next(ctx)
			if e != nil {
				return e
			}
		}
		if incoming == nil {
			return flush(0)
		}
		decoder, e = openTrack(ctx, opts.FFmpeg, *incoming)
		if e != nil {
			return e
		}
		overlap := min(tail.count, fade, int(max(0, incoming.DurationMS)/40))
		// At most another 12 seconds of PCM, never a complete decoded song. Reading
		// the head first also handles inaccurate short-track durations without a gap.
		head := make([]pcmFrame, 0, overlap)
		for range overlap {
			f, e := decoder.read()
			if e != nil {
				return e
			}
			if f == nil {
				break
			}
			head = append(head, *f)
		}
		if e = flush(len(head)); e != nil {
			return e
		}
		for i, b := range head {
			a := tail.pop()
			a.mix, a.mixGain, a.position = b.data, b.gain, b.position
			a.mixFrom, a.mixTo = float64(i)/float64(len(head)), float64(i+1)/float64(len(head))
			if e = emit(a); e != nil {
				return e
			}
			head[i] = pcmFrame{}
		}
	}
}
