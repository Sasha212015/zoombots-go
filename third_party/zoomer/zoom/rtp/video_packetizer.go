package rtp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"

	"github.com/RealKeyboardWarrior/zoomer/zoom/crypto"
)

// VideoFrameMeta describes a camera frame for VideoPacketizer.
type VideoFrameMeta struct {
	Timestamp uint32 // RTP, 90 kHz
	Key       bool   // an IDR
	// TemporalLayer: 0 base, 1 frames nothing else refers to.
	TemporalLayer int
	// LowSpatialLayer marks the lowest of several resolutions Zoom's encoder
	// sends at once (180p); a single-layer sender leaves it unset.
	LowSpatialLayer bool
	// Current and Reference frame ids of the frame-info extension (Zoom's
	// encoder counts in steps of 5; a keyframe refers to itself).
	Current, Reference uint16
	// Ext1 and Ext11: the frame's layer extensions; nil for the defaults
	// (40 00 00, or 47 77 70 for temporal layer 1; 12 00 05).
	Ext1, Ext11 []byte
	// MinPackets: send the frame in at least this many packets (Zoom's
	// encoder spreads base-layer frames over several, e.g. 5 at 720p).
	MinPackets int
}

// VideoMaxPayload is the largest RTP payload VideoPacketizer sends (Zoom's
// MTU); larger frames are split into equal FU-A fragments, as Zoom's
// encoder does.
const VideoMaxPayload = 1200

// VideoPacketizer turns camera frames (Annex B access units) into the
// websocket messages Zoom's own video engine sends (recorded with
// tools/wasmref/video_encode.mjs), which are in the format zoomer receives:
//
//	message: [0x02 00 00 00][RTP]
//	RTP: PT 98, SSRC = user id + 2, marker on a frame's last packet,
//	     extensions 1 (layer), 3 (frame info: flags, current, reference),
//	     5 = 00, 7 = 00, 11 (12 00 05)
//	payload: the frame encrypted as one blob,
//	     [ciphertext length:u32][0x0c][IV:12][0x00][AES-GCM ciphertext][tag:16],
//	     sent as [0x00][blob] or, when larger, split with FU-A ([0x1c][S/E][fragment]).
//
// The frame-info flags: first byte 0x82 | temporal layer 1 (0x20) | low
// spatial layer (0x10) | start (0x08) | end (0x04); second byte start (0x80)
// | end (0x40) | keyframe (0x38) or base temporal layer (0x10).
type VideoPacketizer struct {
	SSRC uint32
	enc  *crypto.AesGcmCrypto
	seq  uint16
	iv   uint64
}

// NewVideoPacketizer returns a packetizer for our camera stream ssrc, with
// the meeting key and our own participant nonce.
func NewVideoPacketizer(ssrc uint32, sharedMeetingKey, ownNonce []byte) (*VideoPacketizer, error) {
	enc, err := crypto.NewAesGcmCrypto(sharedMeetingKey, ownNonce, crypto.KEY_TYPE_VIDEO)
	if err != nil {
		return nil, err
	}
	var r [2]byte
	if _, err := rand.Read(r[:]); err != nil {
		return nil, err
	}
	return &VideoPacketizer{SSRC: ssrc, enc: enc, seq: binary.BigEndian.Uint16(r[:])}, nil
}

// SetState sets the counters (for tests reproducing Zoom's packets).
func (p *VideoPacketizer) SetState(seq uint16, iv uint64) { p.seq, p.iv = seq, iv }

// Packetize returns the messages for one frame.
func (p *VideoPacketizer) Packetize(au []byte, m VideoFrameMeta) ([][]byte, error) {
	if len(au) == 0 {
		return nil, errors.New("rtp: empty frame")
	}
	p.iv++
	blob, err := sealFrame(p.enc, p.iv, au)
	if err != nil {
		return nil, err
	}
	parts, fu := splitFrame(blob, VideoMaxPayload, m.MinPackets)
	ext1, ext11 := m.Ext1, m.Ext11
	if ext1 == nil {
		ext1 = []byte{0x40, 0x00, 0x00}
		if m.TemporalLayer == 1 {
			ext1 = []byte{0x47, 0x77, 0x70}
		}
	}
	if ext11 == nil {
		ext11 = []byte{0x12, 0x00, 0x05}
	}
	msgs := make([][]byte, 0, len(parts))
	for i, part := range parts {
		start, end := i == 0, i == len(parts)-1
		f0, f1 := byte(0x82), byte(0)
		if m.TemporalLayer == 1 {
			f0 |= 0x20
		}
		if m.LowSpatialLayer {
			f0 |= 0x10
		}
		if start {
			f0 |= 0x08
			f1 |= 0x80
		}
		if end {
			f0 |= 0x04
			f1 |= 0x40
		}
		if m.Key {
			f1 |= 0x38
		} else if m.TemporalLayer == 0 {
			f1 |= 0x10
		}
		msg := make([]byte, 0, 4+36+2+len(part))
		msg = append(msg, 0x02, 0, 0, 0)
		marker := byte(0)
		if end {
			marker = 0x80
		}
		msg = append(msg, 0x90, marker|98)
		msg = binary.BigEndian.AppendUint16(msg, p.seq)
		msg = binary.BigEndian.AppendUint32(msg, m.Timestamp)
		msg = binary.BigEndian.AppendUint32(msg, p.SSRC)
		msg = append(msg, 0xbe, 0xde, 0x00, 0x05, 0x12)
		msg = append(msg, ext1[:3]...)
		msg = append(msg, 0x35, f0, f1)
		msg = binary.BigEndian.AppendUint16(msg, m.Current)
		msg = binary.BigEndian.AppendUint16(msg, m.Reference)
		msg = append(msg, 0x50, 0x00, 0x70, 0x00, 0xb2)
		msg = append(msg, ext11[:3]...)
		msg = append(msg, 0x00)
		msg = append(msg, fuHeader(fu, i, len(parts))...)
		msg = append(msg, part...)
		msgs = append(msgs, msg)
		p.seq++
	}
	return msgs, nil
}

// sealFrame encrypts a frame as Zoom's video engines do:
// [ciphertext length:u32][0x0c][IV:12][0x00][ciphertext][tag:16], the IV
// holding the frame counter.
func sealFrame(enc *crypto.AesGcmCrypto, counter uint64, au []byte) ([]byte, error) {
	iv := make([]byte, 12)
	binary.LittleEndian.PutUint64(iv, counter)
	sealed, err := enc.Encrypt(iv, au)
	if err != nil {
		return nil, err
	}
	ct := len(sealed) - 16
	blob := make([]byte, 0, 18+len(sealed))
	blob = binary.BigEndian.AppendUint32(blob, uint32(ct))
	blob = append(blob, 12)
	blob = append(blob, iv...)
	blob = append(blob, 0)
	return append(blob, sealed...), nil
}

// splitFrame cuts an encrypted frame into RTP payloads of at most
// maxPayload bytes (with their 1- or 2-byte header): one part if it fits,
// else equal FU-A fragments, the first ones a byte longer, at least
// minPackets of them.
func splitFrame(blob []byte, maxPayload, minPackets int) (parts [][]byte, fu bool) {
	if 1+len(blob) <= maxPayload && minPackets <= 1 {
		return [][]byte{blob}, false
	}
	frag := maxPayload - 2
	n := (len(blob) + frag - 1) / frag
	if n < minPackets {
		n = minPackets
	}
	size, extra := len(blob)/n, len(blob)%n
	for off, i := 0, 0; i < n; i++ {
		l := size
		if i < extra {
			l++
		}
		parts = append(parts, blob[off:off+l])
		off += l
	}
	return parts, true
}

// fuHeader is the payload header of part i of n: [0x00] for a whole frame,
// else FU-A [0x1c][start 0x80 / end 0x40].
func fuHeader(fu bool, i, n int) []byte {
	if !fu {
		return []byte{0x00}
	}
	h := byte(0)
	if i == 0 {
		h = 0x80
	} else if i == n-1 {
		h = 0x40
	}
	return []byte{0x1c, h}
}
