package teamspeak

// VoicePacket is a decrypted channel packet. Register the handler at creation;
// it runs on the receive loop and must return immediately (use a bounded queue).
// Data is an owned copy. An empty Data payload marks the end of a voice burst.
type VoicePacket struct {
	Sequence uint16
	ClientID uint16
	Codec    byte
	Data     []byte
}

func WithVoiceHandler(handler func(VoicePacket)) ClientOption {
	return func(c *Client) { c.voiceHandler = handler }
}

func (c *Client) SendVoiceEncrypted(data []byte, codec byte) error {
	return c.handler.SendVoiceEncrypted(data, codec)
}
