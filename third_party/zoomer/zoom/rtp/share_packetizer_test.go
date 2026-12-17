package rtp

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

// testdata/share_*.jsonl: streams of Zoom's own share encoder
// (tools/wasmref/share_synth.mjs: synthetic test keys and pictures). From
// Zoom's plaintext frames and their frame info, every packet must be Zoom's,
// byte for byte.
func TestSharePacketizerMatchesZoom(t *testing.T) {
	for _, path := range []string{"testdata/share_text.jsonl", "testdata/share_noise.jsonl"} {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var key, nonce []byte
		var sender int
		var msgs [][]byte
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var r struct {
				Kind, Stream, Data string
				UserID             int `json:"user_id"`
			}
			json.Unmarshal(sc.Bytes(), &r)
			b, _ := hex.DecodeString(r.Data)
			switch {
			case r.Kind == "meeting_key":
				key = b
			case r.Kind == "participant":
				sender, nonce = r.UserID, b
			case r.Kind == "ws" && r.Stream == "s" && len(b) > 4 && b[0] == 0x4d:
				msgs = append(msgs, b)
			}
		}
		f.Close()
		d := NewZoomRtpDecoder(STREAM_TYPE_SCREENSHARE)
		d.ParticipantRoster.SetSharedMeetingKey(key)
		d.ParticipantRoster.AddParticipant(sender, nonce)
		dec, err := d.getDecryptorFor(uint32(sender))
		if err != nil {
			t.Fatal(err)
		}
		p, _ := NewSharePacketizer(uint32(sender), key, nonce)
		frames, packets := 0, 0
		var frame [][]byte
		for _, m := range msgs {
			frame = append(frame, m)
			if m[5]&0x80 == 0 { // marker: the frame's last packet
				continue
			}
			first := frame[0][4:]
			var blob []byte
			for _, fm := range frame {
				pay := fm[4+12+4+20:]
				if len(frame) > 1 {
					pay = pay[2:]
				} else {
					pay = pay[1:]
				}
				blob = append(blob, pay...)
			}
			ct := int(binary.BigEndian.Uint32(blob[0:4]))
			iv := blob[5:17]
			plain, err := dec.Decrypt(iv, blob[18:18+ct+16])
			if err != nil {
				t.Fatalf("%s frame %d: %v", path, frames, err)
			}
			// [12 50 00 00][47 02 flags cur prev base][63 w h][70 session]
			ext := first[16:36]
			flags := ext[6] &^ 0xc0
			meta := ShareFrameMeta{
				Timestamp: binary.BigEndian.Uint32(first[4:8]),
				Key:       flags == 0x38,
				Current:   binary.BigEndian.Uint16(ext[7:9]),
				Previous:  binary.BigEndian.Uint16(ext[9:11]),
				Base:      binary.BigEndian.Uint16(ext[11:13]),
				Width:     binary.BigEndian.Uint16(ext[14:16]),
				Height:    binary.BigEndian.Uint16(ext[16:18]),
				Session:   ext[19],
				Flags:     &flags,
			}
			p.SetState(binary.BigEndian.Uint16(first[2:4]), binary.LittleEndian.Uint64(iv)-1)
			ours, err := p.Packetize(plain, meta)
			if err != nil {
				t.Fatal(err)
			}
			if len(ours) != len(frame) {
				t.Fatalf("%s frame %d: %d packets, Zoom %d", path, frames, len(ours), len(frame))
			}
			for i := range ours {
				if !bytes.Equal(ours[i], frame[i]) {
					t.Fatalf("%s frame %d packet %d differs:\nours %x\nzoom %x", path, frames, i, ours[i][:56], frame[i][:56])
				}
			}
			frames++
			packets += len(frame)
			frame = nil
		}
		if frames == 0 {
			t.Fatalf("%s: no frames", path)
		}
		t.Logf("%s: %d frames, %d packets byte-identical to Zoom's", path, frames, packets)
	}
}
