package transport

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"time"

	"github.com/honeybbq/teamspeak-go/crypto"
)

func TestEncryptedVoiceAcrossSequenceWrap(t *testing.T) {
	id, err := crypto.IdentityFromString(testIdentityForHandler)
	if err != nil {
		t.Fatal(err)
	}
	tc := crypto.NewCrypt(id)
	tc.CryptoInitComplete = true
	h := NewPacketHandler(tc, nil)
	client, server := newTestPair()
	h.conn = client
	t.Cleanup(func() { _ = h.Close() })
	h.packetCounter[PacketTypeVoice] = 65535
	h.generationCounter[PacketTypeVoice] = 2
	for i := range 2 {
		data := []byte{0xfc, 1, 2, 3}
		if err := h.SendVoiceEncrypted(data, 5); err != nil {
			t.Fatal(err)
		}
		packet := readPacket(t, server)
		if packet[12]&byte(PacketFlagUnencrypted) != 0 {
			t.Fatal("voice was not encrypted")
		}
		id := binary.BigEndian.Uint16(packet[8:10])
		gen := uint32(2 + i)
		key, nonce := tc.GetKeyNonce(false, id, gen, byte(PacketTypeVoice), false)
		eax, err := crypto.NewEAX(key)
		crypto.ReleaseKeyBuffer(key)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := eax.Decrypt(nonce, packet[8:13], packet[13:], packet[:8])
		if err != nil {
			t.Fatalf("generation %d authentication: %v", gen, err)
		}
		if binary.BigEndian.Uint16(plain[:2]) != id || plain[2] != 5 || !bytes.Equal(plain[3:], data) {
			t.Fatal("wrong encrypted voice payload")
		}
	}
}

func TestVoiceReceiveMultipleWrapsAndLatePacket(t *testing.T) {
	h := NewPacketHandler(nil, nil)
	cases := []struct {
		id  uint16
		gen uint32
	}{{65534, 0}, {65535, 0}, {0, 1}, {1, 1}, {65535, 0}, {2, 1}, {32768, 1}, {65535, 1}, {0, 2}, {1, 2}}
	for _, kind := range []PacketType{PacketTypeVoice, PacketTypeVoiceWhisper} {
		for _, tc := range cases {
			p := &Packet{ID: tc.id, TypeFlagged: byte(kind)}
			p.GenerationID = h.resolvePacketGeneration(p)
			if p.GenerationID != tc.gen {
				t.Fatalf("type %d packet %d: generation %d, want %d", kind, tc.id, p.GenerationID, tc.gen)
			}
			h.updatePostReceiveState(p)
		}
	}
}

// A response may arrive before the UDP Write call returns to its caller.
type immediateReplyConn struct {
	io.ReadWriteCloser
	write func([]byte)
}

func (c immediateReplyConn) Write(p []byte) (int, error) { c.write(p); return len(p), nil }

func TestReliablePacketImmediateAck(t *testing.T) {
	id, _ := crypto.IdentityFromString(testIdentityForHandler)
	h := NewPacketHandler(crypto.NewCrypt(id), nil)
	h.conn = immediateReplyConn{write: func(raw []byte) {
		payload := []byte{raw[8], raw[9]}
		h.updatePostReceiveState(&Packet{TypeFlagged: byte(PacketTypeAck), Data: payload})
	}}
	if err := h.SendPacket(byte(PacketTypeCommand), []byte("test"), 0); err != nil {
		t.Fatal(err)
	}
	if len(h.ackManager) != 0 {
		t.Fatal("acknowledged packet retained for retransmission")
	}
}

func TestInitResponseRetainsNextStep(t *testing.T) {
	id, _ := crypto.IdentityFromString(testIdentityForHandler)
	h := NewPacketHandler(crypto.NewCrypt(id), nil)
	client, server := newTestPair()
	h.conn = client
	defer h.Close()
	h.OnPacket = func(p *Packet) {
		if err := h.SendPacket(byte(PacketTypeInit1), []byte{1, 2, 3}, 0); err != nil {
			t.Error(err)
		}
	}
	h.handleRawPacket(buildS2CPacket(make([]byte, 8), 0, byte(PacketTypeInit1), []byte{0, 0, 0, 0, 1}))
	_ = readPacket(t, server)
	if h.initPacketCheck == nil {
		t.Fatal("next handshake step lost its retransmission state")
	}
}

func TestRetransmissionPreservesOriginalCiphertext(t *testing.T) {
	id, _ := crypto.IdentityFromString(testIdentityForHandler)
	tc := crypto.NewCrypt(id)
	h := NewPacketHandler(tc, nil)
	client, server := newTestPair()
	h.conn = client
	defer h.Close()
	if err := h.SendPacket(byte(PacketTypeCommand), []byte("clientek fixture"), 0); err != nil {
		t.Fatal(err)
	}
	original := readPacket(t, server)
	// The key exchange completes before the previous command's acknowledgement arrives.
	tc.CryptoInitComplete = true
	for _, rp := range h.ackManager {
		rp.lastSend = time.Now().Add(-time.Second)
	}
	h.checkResends()
	resent := readPacket(t, server)
	if !bytes.Equal(original, resent) {
		t.Fatal("retry re-encrypted an old packet using new session keys")
	}
}

type failedReadConn struct{ closed bool }

func (c *failedReadConn) Read([]byte) (int, error)    { return 0, io.ErrUnexpectedEOF }
func (c *failedReadConn) Write(b []byte) (int, error) { return len(b), nil }
func (c *failedReadConn) Close() error                { c.closed = true; return nil }
func TestReadFailureClosesOtherWorkers(t *testing.T) {
	h := NewPacketHandler(nil, nil)
	conn := &failedReadConn{}
	h.conn = conn
	h.receiveLoop()
	if !conn.closed || !h.closed.Load() {
		t.Fatal("read failure left transport workers alive")
	}
	select {
	case <-h.stopCh:
	default:
		t.Fatal("timers still active")
	}
}

func TestClosedTransportDrainsQueue(t *testing.T) {
	h := NewPacketHandler(nil, nil)
	h.OnPacket = func(*Packet) { t.Error("delivered data after close") }
	for range 3 {
		h.packetProcessCh <- &pooledBuffer{buf: make([]byte, 4096), n: 0}
	}
	h.Close()
	close(h.packetProcessCh)
	h.processLoop()
	if len(h.packetProcessCh) != 0 {
		t.Fatal("closed transport retained receive buffers")
	}
}
