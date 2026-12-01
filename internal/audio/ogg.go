package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// opusPackets reads our FFmpeg encoder's single Ogg/Opus stream. It is not a
// general media demuxer: chained streams and packets over 64 KiB are rejected.
func opusPackets(r io.Reader, emit func([]byte) error) error {
	var packet []byte
	var serial, sequence uint32
	var pageCount, packetCount int
	ended := false
	for {
		header := make([]byte, 27)
		_, err := io.ReadFull(r, header)
		if errors.Is(err, io.EOF) && ended && len(packet) == 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("incomplete Ogg stream: %w", err)
		}
		if ended || string(header[:4]) != "OggS" || header[4] != 0 {
			return errors.New("invalid Ogg stream header")
		}
		flags := header[5]
		if flags&^byte(7) != 0 || (flags&1 != 0) != (len(packet) != 0) {
			return errors.New("invalid Ogg continuation")
		}
		if pageCount == 0 {
			serial = binary.LittleEndian.Uint32(header[14:18])
			if flags&2 == 0 {
				return errors.New("missing Ogg beginning")
			}
		} else if flags&2 != 0 {
			return errors.New("chained Ogg stream is unsupported")
		}
		if binary.LittleEndian.Uint32(header[14:18]) != serial || binary.LittleEndian.Uint32(header[18:22]) != sequence {
			return errors.New("Ogg stream sequence mismatch")
		}
		sequence++
		pageCount++
		laces := make([]byte, int(header[26]))
		if _, err := io.ReadFull(r, laces); err != nil {
			return err
		}
		size := 0
		for _, n := range laces {
			size += int(n)
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return err
		}
		checksum := binary.LittleEndian.Uint32(header[22:26])
		clear(header[22:26])
		if oggCRC(header, laces, body) != checksum {
			return errors.New("Ogg checksum mismatch")
		}
		for _, n := range laces {
			if len(packet)+int(n) > 65536 {
				return errors.New("Ogg packet exceeds 64 KiB")
			}
			packet = append(packet, body[:int(n)]...)
			body = body[int(n):]
			if n == 255 {
				continue
			}
			switch packetCount {
			case 0:
				if len(packet) != 19 || !bytes.HasPrefix(packet, []byte("OpusHead")) || packet[8] != 1 || packet[9] != 2 || packet[18] != 0 {
					return errors.New("encoder must produce stereo Opus mapping family 0")
				}
			case 1:
				if !bytes.HasPrefix(packet, []byte("OpusTags")) {
					return errors.New("missing Opus tags")
				}
			default:
				if !is20msOpus(packet) {
					return errors.New("encoder returned a non-20ms Opus packet")
				}
				if err := emit(packet); err != nil {
					return err
				}
			}
			packetCount++
			packet = nil // ownership of emitted packet belongs to the consumer
		}
		ended = flags&4 != 0
		if ended && (packetCount < 3 || len(packet) != 0) {
			return errors.New("empty or incomplete Opus stream")
		}
	}
}

func oggCRC(parts ...[]byte) uint32 {
	var crc uint32
	for _, part := range parts {
		for _, b := range part {
			crc ^= uint32(b) << 24
			for range 8 {
				if crc&0x80000000 != 0 {
					crc = (crc << 1) ^ 0x04c11db7
				} else {
					crc <<= 1
				}
			}
		}
	}
	return crc
}

// oggPage contains one complete packet, as used by our bounded Opus frames.
func oggPage(packet []byte, sequence uint32, granule uint64, flags byte) []byte {
	header := make([]byte, 27)
	copy(header, "OggS")
	header[5] = flags
	binary.LittleEndian.PutUint64(header[6:], granule)
	binary.LittleEndian.PutUint32(header[14:], 42)
	binary.LittleEndian.PutUint32(header[18:], sequence)
	laces := make([]byte, len(packet)/255+1)
	for i := range len(laces) - 1 {
		laces[i] = 255
	}
	laces[len(laces)-1] = byte(len(packet) % 255)
	header[26] = byte(len(laces))
	binary.LittleEndian.PutUint32(header[22:], oggCRC(header, laces, packet))
	return append(append(header, laces...), packet...)
}

// OpusPreview wraps the already encoded 48 kHz stereo packets in a live Ogg
// stream (RFC 7845). It does not decode, resample, or change channel volume.
type OpusPreview struct {
	sequence uint32
	samples  uint64
}

func (s *OpusPreview) Headers() []byte {
	s.sequence, s.samples = 2, 0
	// Start at the next available frame; no encoder startup samples to skip.
	head := append([]byte("OpusHead"), 1, 2, 0, 0, 128, 187, 0, 0, 0, 0, 0)
	return append(oggPage(head, 0, 0, 2), oggPage(append([]byte("OpusTags"), make([]byte, 8)...), 1, 0, 0)...)
}

func (s *OpusPreview) Packet(packet []byte) ([]byte, error) {
	if len(packet) > 1275 || !is20msOpus(packet) {
		return nil, errors.New("invalid preview Opus frame")
	}
	s.samples += FrameSamples
	page := oggPage(packet, s.sequence, s.samples, 0)
	s.sequence++
	return page, nil
}

// Duration from the Opus TOC (RFC 6716, section 3.1), in 48 kHz samples.
func is20msOpus(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	config := p[0] >> 3
	var samples int
	switch {
	case config >= 16:
		samples = 120 << (config & 3)
	case config >= 12:
		samples = 480 << (config & 1)
	default:
		samples = [...]int{480, 960, 1920, 2880}[config&3]
	}
	count := 1
	switch p[0] & 3 {
	case 1, 2:
		count = 2
	case 3:
		if len(p) < 2 {
			return false
		}
		count = int(p[1] & 63)
	}
	return samples*count == FrameSamples
}
