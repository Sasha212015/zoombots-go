package ext

import (
	"encoding/hex"
	"fmt"
	"log"

	"github.com/pion/rtp"
)

func DecodeAudioMetadata(rtpPacket *rtp.Packet) (*RtpMetadata, error) {
	// 1. Decode RTP extensions
	extensions := rtpPacket.GetExtensionIDs()
	for _, id := range extensions {
		switch id {
		default:
			extensionData := rtpPacket.GetExtension(id)
			log.Printf("rtp extensions found unknown ext id=%v data=%v", id, hex.EncodeToString(extensionData))
		}
	}

	// 113 (current clients, 2026): the encryption header moved into the payload:
	// [len ciphertext:2][len iv:1][iv:12][0x00][ciphertext][tag:16].
	// Extension 6 is still present (9 bytes) but no longer carries the IV.
	// Verified against Zoom's own audio wasm with tools/wasmref.
	if rtpPacket.PayloadType == 113 {
		return &RtpMetadata{AudioHeaderInPayload: true}, nil
	}

	if rtpPacket.PayloadType == 99 || rtpPacket.PayloadType == 112 {
		// Expected payload format
	} else {
		return nil, fmt.Errorf("payload type has unexpected value %v", rtpPacket.PayloadType)
	}

	audioHeader := rtpPacket.GetExtension(RTP_EXTENSION_ID_AUDIO_IV)
	if len(audioHeader) != 9 {
		return nil, fmt.Errorf("rtp extension audio iv expected length %v received %v", 9, len(audioHeader))
	}

	return &RtpMetadata{
		AudioHeaderEncryptedPayload: audioHeader,
	}, nil
}
