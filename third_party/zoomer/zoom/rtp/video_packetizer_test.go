package rtp

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Round trip: what we send, zoomer's own receive path reassembles and decrypts.
func TestVideoPacketizerRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	nonce := bytes.Repeat([]byte{0x07}, 16)
	userID := 0x01001c00
	p, err := NewVideoPacketizer(uint32(userID+2), key, nonce)
	if err != nil {
		t.Fatal(err)
	}
	d := NewZoomRtpDecoder(STREAM_TYPE_VIDEO)
	d.ParticipantRoster.SetSharedMeetingKey(key)
	d.ParticipantRoster.AddParticipant(userID, nonce)
	frame := func(i, n int) []byte {
		b := []byte{0, 0, 0, 1, 0x65}
		if i > 0 {
			b[4] = 0x41
		}
		for len(b) < n {
			b = append(b, byte(len(b)*7+i))
		}
		return b
	}
	sizes := []int{4000, 300, 1500, 9000, 50}
	var got [][]byte
	for i, n := range sizes {
		msgs, err := p.Packetize(frame(i, n), VideoFrameMeta{Timestamp: uint32(1000 + i*6000), Key: i == 0, Current: uint16(5 * i), Reference: uint16(5 * (i - 1))})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			if len(m) > 1200 || m[0] != 0x02 {
				t.Fatalf("message of %d bytes, type %x", len(m), m[0])
			}
			samples, err := d.Decode(m[4:])
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range samples {
				got = append(got, s.Data)
			}
		}
	}
	// the assembler emits a frame once the next one starts
	if len(got) < len(sizes)-1 {
		t.Fatalf("%d frames back", len(got))
	}
	for i := range got {
		if !bytes.Equal(got[i], frame(i, sizes[i])) {
			t.Fatalf("frame %d differs", i)
		}
	}
}

// With WASMREF_VIDEO_SENT (tools/wasmref/video_encode.mjs output, comma
// separated for several) and the capture it was made from
// (WASMREF_VIDEO_CAPTURE, for the keys): from Zoom's plaintext frames and
// their frame info, every packet must be Zoom's, byte for byte.
func TestVideoPacketizerMatchesZoom(t *testing.T) {
	sentPaths, capPath := os.Getenv("WASMREF_VIDEO_SENT"), os.Getenv("WASMREF_VIDEO_CAPTURE")
	if sentPaths == "" || capPath == "" {
		t.Skip("set WASMREF_VIDEO_SENT and WASMREF_VIDEO_CAPTURE")
	}
	lines := func(path string) []string {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var out []string
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			out = append(out, sc.Text())
		}
		return out
	}
	var key []byte
	var self int
	parts := map[int][]byte{}
	for _, l := range lines(capPath) {
		var r struct {
			Kind, Data string
			UserID     int `json:"user_id"`
		}
		json.Unmarshal([]byte(l), &r)
		b, _ := hex.DecodeString(r.Data)
		switch r.Kind {
		case "session":
			self = r.UserID
		case "meeting_key":
			key = b
		case "participant":
			parts[r.UserID] = b
		}
	}
	for _, sentPath := range strings.Split(sentPaths, ",") {
		d := NewZoomRtpDecoder(STREAM_TYPE_VIDEO)
		d.ParticipantRoster.SetSharedMeetingKey(key)
		for id, n := range parts {
			d.ParticipantRoster.AddParticipant(id, n)
		}
		dec, err := d.getDecryptorFor(uint32(self + 2))
		if err != nil {
			t.Fatal(err)
		}
		p, _ := NewVideoPacketizer(uint32(self+2), key, parts[self])
		// group Zoom's packets into frames
		var frame [][]byte
		packets, frames := 0, 0
		check := func() {
			if len(frame) == 0 {
				return
			}
			first := frame[0][4:]
			var blob []byte
			for _, m := range frame {
				pay := m[4+12+4+20:]
				if len(frame) > 1 {
					pay = pay[2:] // FU-A
				} else {
					pay = pay[1:]
				}
				blob = append(blob, pay...)
			}
			ct := int(binary.BigEndian.Uint32(blob[0:4]))
			iv := blob[5:17]
			plain, err := dec.Decrypt(iv, blob[18:18+ct+16])
			if err != nil {
				t.Fatalf("%s frame %d: %v", sentPath, frames, err)
			}
			ext := first[16:36]
			// [12 ext1:3][35 f0 f1 cur:2 ref:2][50 00][70 00][b2 ext11:3][00]
			f0 := ext[5]
			meta := VideoFrameMeta{
				Timestamp:       binary.BigEndian.Uint32(first[4:8]),
				Key:             ext[6]&0x38 == 0x38,
				LowSpatialLayer: f0&0x10 != 0,
				Current:         binary.BigEndian.Uint16(ext[7:9]),
				Reference:       binary.BigEndian.Uint16(ext[9:11]),
				Ext1:            append([]byte(nil), ext[1:4]...),
				Ext11:           append([]byte(nil), ext[16:19]...),
				MinPackets:      len(frame),
			}
			if f0&0x20 != 0 {
				meta.TemporalLayer = 1
			}
			p.SetState(binary.BigEndian.Uint16(first[2:4]), binary.LittleEndian.Uint64(iv)-1)
			ours, err := p.Packetize(plain, meta)
			if err != nil {
				t.Fatal(err)
			}
			if len(ours) != len(frame) {
				t.Fatalf("%s frame %d: %d packets, Zoom %d", sentPath, frames, len(ours), len(frame))
			}
			for i := range ours {
				if !bytes.Equal(ours[i], frame[i]) {
					t.Fatalf("%s frame %d packet %d differs:\nours %x\nzoom %x", sentPath, frames, i, ours[i][:60], frame[i][:60])
				}
			}
			packets += len(frame)
			frames++
			frame = nil
		}
		for _, l := range lines(sentPath) {
			var r struct {
				Data string
				Type int
			}
			json.Unmarshal([]byte(l), &r)
			if r.Type != 2 {
				continue
			}
			b, _ := hex.DecodeString(r.Data)
			msg := append([]byte{0x02, 0, 0, 0}, b...)
			frame = append(frame, msg)
			if b[1]&0x80 != 0 { // marker: last packet of the frame
				check()
			}
		}
		check()
		t.Logf("%s: %d frames, %d packets byte-identical to Zoom's", sentPath, frames, packets)
	}
}
