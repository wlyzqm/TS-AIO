package audio

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"ts-aio/internal/toolpath"
)

var errFFmpegMissing = errors.New("缺少 FFmpeg，请使用完整发行包，或将工具放入程序旁的 tools 目录")

type Loudness struct {
	DurationMS     int64   `json:"duration_ms"`
	IntegratedLUFS float64 `json:"integrated_lufs"`
	TruePeakDB     float64 `json:"true_peak_db"`
	GainDB         float64 `json:"gain_db"`
	PeakLimited    bool    `json:"peak_limited"`
	Silent         bool    `json:"silent"`
}

// Analyze measures the entire cached track once. Play applies only this fixed
// gain, so differences between quiet/loud passages are retained without pumping.
func Analyze(ctx context.Context, ffmpeg, source string, targetLUFS, peakDB float64) (Loudness, error) {
	if !finite(targetLUFS) || !finite(peakDB) || targetLUFS < -70 || targetLUFS > -5 || peakDB < -9 || peakDB > 0 {
		return Loudness{}, errors.New("invalid loudness target (-70…-5 LUFS) or peak (-9…0 dBTP)")
	}
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() {
		return Loudness{}, errors.New("loudness source must be a local regular file")
	}
	if ffmpeg == "" {
		ffmpeg = toolpath.Find("ffmpeg")
		if ffmpeg == "" {
			return Loudness{}, errFFmpegMissing
		}
	}
	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "info", "-threads", "1", "-filter_threads", "1", "-protocol_whitelist", "file,pipe", "-i", source,
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-ac", "2", "-af", "aformat=sample_rates=48000:channel_layouts=stereo,ebur128=peak=true:framelog=verbose", "-c:a", "pcm_s16le", "-f", "s16le", "pipe:1")
	var log tailLog
	var decoded decodedPCMCount
	cmd.Stderr = &log
	cmd.Stdout = &decoded
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Loudness{}, ctx.Err()
		}
		return Loudness{}, fmt.Errorf("loudness analysis: %w: %s", err, log.String())
	}
	measured, err := parseLoudness(log.String(), targetLUFS, peakDB)
	if err != nil {
		return measured, err
	}
	// Some FFmpeg versions report the timestamp at the start of the final EBU
	// frame, undercounting by 100 ms. Count discarded 48 kHz stereo s16 samples
	// instead; no decoded audio is retained in memory or on disk.
	measured.DurationMS = int64(decoded) * 1000 / (48000 * 2 * 2)
	if measured.DurationMS <= 0 {
		return measured, errors.New("FFmpeg did not report a decoded duration")
	}
	return measured, nil
}

type decodedPCMCount int64

func (n *decodedPCMCount) Write(data []byte) (int, error) {
	*n += decodedPCMCount(len(data))
	return len(data), nil
}

func parseLoudness(log string, targetLUFS, peakDB float64) (Loudness, error) {
	start := strings.LastIndex(log, "Summary:")
	if start < 0 {
		return Loudness{}, errors.New("FFmpeg did not return loudness measurements")
	}
	var integrated, peak string
	truePeak := false
	for _, line := range strings.Split(log[start:], "\n") {
		fields := strings.Fields(line)
		if strings.TrimSpace(line) == "True peak:" {
			truePeak = true
		}
		if len(fields) >= 2 && fields[0] == "I:" {
			integrated = fields[1]
		}
		if truePeak && len(fields) >= 2 && fields[0] == "Peak:" {
			peak = fields[1]
		}
	}
	i, ie := strconv.ParseFloat(integrated, 64)
	tp, te := strconv.ParseFloat(peak, 64)
	if ie != nil || te != nil {
		return Loudness{}, errors.New("invalid loudness measurements")
	}
	if (i <= -70 || math.IsInf(i, -1)) && math.IsInf(tp, -1) {
		return Loudness{Silent: true}, nil
	}
	if !finite(i) || !finite(tp) {
		return Loudness{}, errors.New("non-finite loudness measurement")
	}
	desired, limit := targetLUFS-i, peakDB-tp
	return Loudness{IntegratedLUFS: i, TruePeakDB: tp, GainDB: min(desired, limit), PeakLimited: desired > limit}, nil
}

func finite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }
