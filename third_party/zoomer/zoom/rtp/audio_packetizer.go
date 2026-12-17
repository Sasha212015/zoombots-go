package rtp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/crypto"
)

// AudioStartCommand is what Zoom's audio engine (audio.simd.wasm, SDK 6.10.0)
// sends on the audio websocket before its first media packet.
var AudioStartCommand = []byte{0x6c, 0x01, 0x00, 0x00, 0x15, 0x01, 0x00, 0x00, 0x00, 0x00, 0x01, 0x01, 0x00, 0x37, 0x01, 0x01, 0x03, 0x00, 0x00, 0x00, 0x00}

// AudioPacketizer turns Opus packets into the websocket messages Zoom's own
// audio engine sends (recorded with tools/wasmref/audio_encode.mjs), which
// are in the same format as the audio zoomer receives:
//
//	[0x6b 06 0000 0f 01 00000000 11 24 ff][counter:u16][ms since start:u32][00 06][RTP length:u16][RTP]
//	RTP: version 2, extension, PT 113, marker on the first packet, SSRC = user id + 1,
//	     extension 50 e4 00 68 (id 5: audio level; id 6: points at the payload header)
//	payload: [ciphertext length:u16][0x0c][IV:12][0x00][AES-GCM ciphertext][tag:16]
//
// The payload is encrypted with the key derived from the meeting key and our
// own secret nonce (audio key type), as receivers decrypt it.
type AudioPacketizer struct {
	SSRC    uint32
	enc     *crypto.AesGcmCrypto
	seq     uint16
	ts      uint32
	counter uint16
	iv      uint64
	start   time.Time // the ms field counts from here (default: the first packet)
	sent    int
}

// NewAudioPacketizer returns a packetizer for our audio stream ssrc, with
// the meeting key and our own participant nonce (our Zoom id, decoded).
func NewAudioPacketizer(ssrc uint32, sharedMeetingKey, ownNonce []byte) (*AudioPacketizer, error) {
	enc, err := crypto.NewAesGcmCrypto(sharedMeetingKey, ownNonce, crypto.KEY_TYPE_AUDIO)
	if err != nil {
		return nil, err
	}
	var r [6]byte
	if _, err := rand.Read(r[:]); err != nil {
		return nil, err
	}
	return &AudioPacketizer{SSRC: ssrc, enc: enc, seq: binary.BigEndian.Uint16(r[0:2]), ts: binary.BigEndian.Uint32(r[2:6])}, nil
}

// SetState sets the counters (for tests reproducing Zoom's packets).
func (p *AudioPacketizer) SetState(seq uint16, ts uint32, counter uint16, iv uint64, start time.Time) {
	p.seq, p.ts, p.counter, p.iv, p.start = seq, ts, counter, iv, start
}

// Packetize returns the message for one Opus packet of samples samples (at
// 48 kHz), sent at now.
func (p *AudioPacketizer) Packetize(opus []byte, samples int, now time.Time) ([]byte, error) {
	if len(opus) == 0 || len(opus) > 1200 {
		return nil, errors.New("rtp: Opus packet empty or too long")
	}
	first := p.sent == 0
	if p.start.IsZero() {
		p.start = now
	}
	p.iv++
	iv := make([]byte, 12)
	binary.LittleEndian.PutUint64(iv, p.iv)
	sealed, err := p.enc.Encrypt(iv, opus)
	if err != nil {
		return nil, err
	}
	ct := len(sealed) - 16
	payload := make([]byte, 0, 16+len(sealed))
	payload = append(payload, byte(ct>>8), byte(ct), 12)
	payload = append(payload, iv...)
	payload = append(payload, 0)
	payload = append(payload, sealed...)

	rtpPkt := make([]byte, 0, 20+len(payload))
	marker := byte(0)
	if first {
		marker = 0x80
	}
	rtpPkt = append(rtpPkt, 0x90, marker|113)
	rtpPkt = binary.BigEndian.AppendUint16(rtpPkt, p.seq)
	rtpPkt = binary.BigEndian.AppendUint32(rtpPkt, p.ts)
	rtpPkt = binary.BigEndian.AppendUint32(rtpPkt, p.SSRC)
	rtpPkt = append(rtpPkt, 0xbe, 0xde, 0x00, 0x01, 0x50, 0xe4, 0x00, 0x68)
	rtpPkt = append(rtpPkt, payload...)

	msg := []byte{0x6b, 0x06, 0x00, 0x00, 0x0f, 0x01, 0x00, 0x00, 0x00, 0x00, 0x11, 0x24, 0xff}
	msg = binary.BigEndian.AppendUint16(msg, p.counter)
	msg = binary.BigEndian.AppendUint32(msg, uint32(now.Sub(p.start)/time.Millisecond))
	msg = append(msg, 0x00, 0x06)
	msg = binary.BigEndian.AppendUint16(msg, uint16(len(rtpPkt)))
	msg = append(msg, rtpPkt...)

	p.seq++
	p.ts += uint32(samples)
	p.counter++
	p.sent++
	return msg, nil
}
