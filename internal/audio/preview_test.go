package audio

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"time"
	"ts-aio/internal/toolpath"
)

func TestOpusPreviewDecode(t *testing.T) {
	ffmpeg := toolpath.Find("ffmpeg")
	if ffmpeg == "" {
		t.Skip("FFmpeg required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	control, _ := NewControl(50)
	var stream OpusPreview
	var data bytes.Buffer
	data.Write(stream.Headers())
	stats, err := Play(ctx, sineWAV(t, 1), control, Options{}, func(packet []byte) error {
		page, err := stream.Packet(packet)
		if err == nil {
			data.Write(page)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-threads", "1", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	cmd.Stdin = &data
	decoded, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) != int(stats.Packets)*FrameSamples*4 || bytes.Equal(decoded, make([]byte, len(decoded))) {
		t.Fatalf("invalid stereo preview: bytes=%d packets=%d", len(decoded), stats.Packets)
	}
	if _, err := stream.Packet([]byte{0}); err == nil {
		t.Fatal("invalid packet accepted")
	}
	t.Logf("decoded %d stereo frames without transcoding", stats.Packets)
}
