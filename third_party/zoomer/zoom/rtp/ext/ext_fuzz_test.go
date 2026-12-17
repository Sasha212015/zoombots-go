package ext

import (
	"bytes"
	"io"
	"log"
	"os"
	"testing"

	"github.com/pion/rtp"
)

// The frame-info extension: Unmarshal then Marshal gives the 8 bytes back.
func FuzzFrameInfoRoundTrip(f *testing.F) {
	f.Add([]byte{2, 192, 0, 114, 0, 113, 0, 1})
	f.Add([]byte{2, 0xb8, 0x0a, 0x09, 0x0a, 0x09, 0x0a, 0x09})
	f.Fuzz(func(t *testing.T, b []byte) {
		var e RtpExtFrameInfo
		if err := e.Unmarshal(b); err != nil {
			return
		}
		m, err := e.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(m, b[:8]) {
			t.Fatalf("Marshal(Unmarshal(%x)) = %x", b[:8], m)
		}
	})
}

func FuzzResolutionRoundTrip(f *testing.F) {
	f.Add([]byte{0x05, 0x00, 0x02, 0xd0})
	f.Fuzz(func(t *testing.T, b []byte) {
		var e RtpExtResolution
		if err := e.Unmarshal(b); err != nil {
			return
		}
		m, _ := e.Marshal()
		if !bytes.Equal(m, b[:4]) {
			t.Fatalf("Marshal(Unmarshal(%x)) = %x", b[:4], m)
		}
	})
}

// The metadata decoders on any RTP packet pion parses: no panics.
func FuzzDecodeMetadata(f *testing.F) {
	f.Add([]byte{0x90, 0x63, 0, 1, 0, 0, 0, 1, 1, 0, 4, 3, 0xbe, 0xde, 0, 5, 0x12, 0x50, 0, 0, 0x47, 2, 0xf8, 0, 3, 0, 3, 0, 3, 0x63, 1, 0x40, 0, 0xc0, 0x70, 1, 0, 0, 0, 0})
	f.Add([]byte{0x90, 0x62, 0, 1, 0, 0, 0, 1, 1, 0, 4, 2, 0xbe, 0xde, 0, 2, 0x35, 0, 0x38, 0, 5, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0x90, 0x70, 0, 1, 0, 0, 0, 1, 1, 0, 4, 1, 0xbe, 0xde, 0, 3, 0x68, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0, 0, 0xaa})
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	f.Fuzz(func(t *testing.T, b []byte) {
		var p rtp.Packet
		// pion/rtp 1.7 panics on some malformed header extensions;
		// ZoomRtpDecoder.Decode recovers from that (TestDecodeMalformedExtension),
		// here such packets are just skipped.
		parsed := func() (ok bool) {
			defer func() {
				if recover() != nil {
					ok = false
				}
			}()
			return p.Unmarshal(b) == nil
		}()
		if !parsed {
			return
		}
		DecodeScreenShareMetadata(&p)
		DecodeVideoMetadata(&p)
		DecodeAudioMetadata(&p)
	})
}
