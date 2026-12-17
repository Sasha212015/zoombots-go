package rtp

import (
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/RealKeyboardWarrior/zoomer/zoom/crypto"
)

// Receiving: Zoom's RTP payloads unpacked and decrypted, the reverse of
// the packetizers in this package. ZoomRtpDecoder uses them through
// pion's samplebuilder and FrameAssembler (rtp.Depacketizer).
//
// Video and share payloads are [0x00][blob] or FU-A fragments
// ([0x1c][S/E][fragment]) of one encrypted blob per frame; audio payloads
// are one encrypted blob each. A blob is
// [ciphertext length][0x0c][IV:12][0x00][ciphertext][tag:16].

const (
	fuA     = 28 // FU-A NAL unit type
	fuStart = 0x80
	fuEnd   = 0x40
)

var (
	errPayloadLength = errors.New("rtp: payload too short")
	errFragmentStart = errors.New("rtp: FU-A fragment without its start")
)

// AudioPlaintextHook, when set, is called with the IV and decrypted
// payload of every audio packet (zoom's optional session capture).
var AudioPlaintextHook func(iv, plaintext []byte)

func isSingle(b byte) bool     { return b == 0x00 }
func isFragmented(b byte) bool { return b&0x1f == fuA }

// fuReassembler joins FU-A fragments; single payloads pass through.
type fuReassembler struct {
	mu     sync.Mutex
	buffer []byte
}

// unmarshal returns the complete blob, or an empty slice while fragments
// are still coming.
func (r *fuReassembler) unmarshal(data []byte) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(data) < 1 {
		return nil, errPayloadLength
	}
	switch {
	case isFragmented(data[0]):
		if len(data) < 3 {
			return nil, errPayloadLength
		}
		if len(r.buffer) == 0 && data[1]&fuStart == 0 {
			return nil, errFragmentStart
		}
		r.buffer = append(r.buffer, data[2:]...)
		if data[1]&fuEnd == 0 {
			return []byte{}, nil
		}
		complete := r.buffer
		r.buffer = nil
		return complete, nil
	case isSingle(data[0]):
		if len(data) < 2 {
			return nil, errPayloadLength
		}
		return data[1:], nil
	}
	return nil, fmt.Errorf("rtp: unknown payload format %#x", data[0])
}

// decryptBlob opens [ciphertext length][0x0c][IV][0x00][ciphertext][tag].
func decryptBlob(dec *crypto.AesGcmCrypto, blob []byte) (iv, plaintext []byte, err error) {
	p := &crypto.RtpEncryptedPayload{}
	if err := p.Unmarshal(blob); err != nil {
		return nil, nil, err
	}
	log.Printf("body iv=%v body=%v tag=%v", hex.EncodeToString(p.IV), hex.EncodeToString(p.Ciphertext), hex.EncodeToString(p.Tag))
	plaintext, err = dec.Decrypt(p.IV, append(p.Ciphertext, p.Tag...))
	if err != nil {
		return nil, nil, err
	}
	log.Printf("rtp: decrypted=%v", hex.EncodeToString(plaintext))
	return p.IV, plaintext, nil
}

// videoDepacketizer: camera video and screen share.
type videoDepacketizer struct {
	fu  fuReassembler
	dec *crypto.AesGcmCrypto
}

func newVideoDepacketizer(dec *crypto.AesGcmCrypto) *videoDepacketizer {
	return &videoDepacketizer{dec: dec}
}

func (d *videoDepacketizer) Unmarshal(packet []byte) ([]byte, error) {
	blob, err := d.fu.unmarshal(packet)
	if err != nil || len(blob) == 0 {
		return blob, err
	}
	_, plaintext, err := decryptBlob(d.dec, blob)
	return plaintext, err
}

// IsPartitionHead: the first packet of a frame.
func (*videoDepacketizer) IsPartitionHead(payload []byte) bool {
	if len(payload) < 2 {
		return false
	}
	return isSingle(payload[0]) || (isFragmented(payload[0]) && payload[1]&fuStart != 0)
}

// IsPartitionTail: the last packet of a frame.
func (*videoDepacketizer) IsPartitionTail(marker bool, payload []byte) bool {
	if len(payload) < 2 {
		return false
	}
	if isSingle(payload[0]) {
		return true
	}
	if !isFragmented(payload[0]) {
		return false
	}
	end := payload[1]&fuEnd != 0
	if marker != end {
		log.Printf("rtp: marker %v but FU-A end %v", marker, end)
	}
	return end
}

// audioDepacketizer: one Opus packet per RTP packet.
type audioDepacketizer struct {
	dec *crypto.AesGcmCrypto
}

func newAudioDepacketizer(dec *crypto.AesGcmCrypto) *audioDepacketizer {
	return &audioDepacketizer{dec: dec}
}

func (d *audioDepacketizer) Unmarshal(packet []byte) ([]byte, error) {
	iv, plaintext, err := decryptBlob(d.dec, packet)
	if err != nil {
		log.Printf("audio: %v", err)
		return nil, err
	}
	if AudioPlaintextHook != nil {
		AudioPlaintextHook(iv, plaintext)
	}
	return plaintext, nil
}

func (*audioDepacketizer) IsPartitionHead([]byte) bool       { return true }
func (*audioDepacketizer) IsPartitionTail(bool, []byte) bool { return true }
