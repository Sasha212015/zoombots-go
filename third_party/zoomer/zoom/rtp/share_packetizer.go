package rtp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"

	"github.com/RealKeyboardWarrior/zoomer/zoom/crypto"
)

// ShareFrameMeta describes a screen-share frame for SharePacketizer.
type ShareFrameMeta struct {
	Timestamp uint32 // RTP, 90 kHz
	Key       bool   // an IDR
	// Current, Previous and Base frame ids of the frame-info extension
	// (Zoom's encoder counts in steps of 5; a keyframe is its own previous
	// and base, a P frame refers to the previous frame and the last keyframe).
	Current, Previous, Base uint16
	// Width and Height of the shared screen (resolution extension).
	Width, Height uint16
	// Session: Zoom's share session (extension 7; Zoom's decoder drops
	// packets of another session).
	Session uint8
	// Flags overrides the frame-info flags without start/end (0x38 keyframe, 0x20 otherwise).
	Flags *byte
}

// ShareMaxPayload is the largest RTP payload of Zoom's share encoder.
const ShareMaxPayload = 994

// SharePacketizer turns screen-share frames (Annex B access units) into the
// websocket messages Zoom's own share encoder sends (recorded with
// tools/wasmref/share_synth.mjs), the format zoomer receives:
//
//	message: [0x4d 00 00 00][RTP]
//	RTP: PT 99, SSRC = the share SSRC the server assigned, marker on the
//	     last packet, extensions 1 (50 00 00), 4 (frame info
//	     [02][flags][current][previous][base]), 6 (width, height), 7 (session)
//	payload: as camera video, the frame encrypted as one blob, as
//	     [0x00][blob] or FU-A fragments.
type SharePacketizer struct {
	SSRC uint32
	enc  *crypto.AesGcmCrypto
	seq  uint16
	iv   uint64
}

// NewSharePacketizer returns a packetizer for our share stream ssrc, with
// the sharing key and our own participant nonce.
func NewSharePacketizer(ssrc uint32, sharingKey, ownNonce []byte) (*SharePacketizer, error) {
	enc, err := crypto.NewAesGcmCrypto(sharingKey, ownNonce, crypto.KEY_TYPE_SCREENSHARE)
	if err != nil {
		return nil, err
	}
	var r [2]byte
	if _, err := rand.Read(r[:]); err != nil {
		return nil, err
	}
	return &SharePacketizer{SSRC: ssrc, enc: enc, seq: binary.BigEndian.Uint16(r[:])}, nil
}

// SetState sets the counters (for tests reproducing Zoom's packets).
func (p *SharePacketizer) SetState(seq uint16, iv uint64) { p.seq, p.iv = seq, iv }

// Packetize returns the messages for one frame.
func (p *SharePacketizer) Packetize(au []byte, m ShareFrameMeta) ([][]byte, error) {
	if len(au) == 0 {
		return nil, errors.New("rtp: empty frame")
	}
	p.iv++
	blob, err := sealFrame(p.enc, p.iv, au)
	if err != nil {
		return nil, err
	}
	parts, fu := splitFrame(blob, ShareMaxPayload, 0)
	flags := byte(0x20)
	if m.Key {
		flags = 0x38
	}
	if m.Flags != nil {
		flags = *m.Flags
	}
	msgs := make([][]byte, 0, len(parts))
	for i, part := range parts {
		f := flags
		if i == 0 {
			f |= 0x80
		}
		if i == len(parts)-1 {
			f |= 0x40
		}
		msg := make([]byte, 0, 4+32+2+len(part))
		msg = append(msg, 0x4d, 0, 0, 0)
		marker := byte(0)
		if i == len(parts)-1 {
			marker = 0x80
		}
		msg = append(msg, 0x90, marker|99)
		msg = binary.BigEndian.AppendUint16(msg, p.seq)
		msg = binary.BigEndian.AppendUint32(msg, m.Timestamp)
		msg = binary.BigEndian.AppendUint32(msg, p.SSRC)
		msg = append(msg, 0xbe, 0xde, 0x00, 0x05, 0x12, 0x50, 0x00, 0x00, 0x47, 0x02, f)
		msg = binary.BigEndian.AppendUint16(msg, m.Current)
		msg = binary.BigEndian.AppendUint16(msg, m.Previous)
		msg = binary.BigEndian.AppendUint16(msg, m.Base)
		msg = append(msg, 0x63)
		msg = binary.BigEndian.AppendUint16(msg, m.Width)
		msg = binary.BigEndian.AppendUint16(msg, m.Height)
		msg = append(msg, 0x70, m.Session)
		msg = append(msg, fuHeader(fu, i, len(parts))...)
		msg = append(msg, part...)
		msgs = append(msgs, msg)
		p.seq++
	}
	return msgs, nil
}
