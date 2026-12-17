package rtp

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"os"
	"testing"
	"time"

	pionrtp "github.com/pion/rtp"
)

var (
	fuzzKey    = bytes.Repeat([]byte{0x42}, 32)
	fuzzNonce  = bytes.Repeat([]byte{0x07}, 16)
	fuzzUserID = 0x01001c00
)

// shareCapture reads a committed synthetic share capture: its key, the
// sender's nonce and user id, and its RTP packets (websocket prefix off).
func shareCapture(tb testing.TB, path string) (key, nonce []byte, sender int, pkts [][]byte) {
	f, err := os.Open(path)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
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
			pkts = append(pkts, b[4:])
		}
	}
	return
}

// splitPackets cuts fuzzer bytes into packets, each [len:2][bytes].
func splitPackets(b []byte) [][]byte {
	var out [][]byte
	for len(b) >= 2 {
		n := int(binary.BigEndian.Uint16(b))
		b = b[2:]
		if n > len(b) {
			n = len(b)
		}
		out = append(out, b[:n])
		b = b[n:]
	}
	return out
}

func joinPackets(pkts [][]byte) []byte {
	var out []byte
	for _, p := range pkts {
		out = binary.BigEndian.AppendUint16(out, uint16(len(p)))
		out = append(out, p...)
	}
	return out
}

func quietLog(tb testing.TB) {
	log.SetOutput(io.Discard)
	tb.Cleanup(func() { log.SetOutput(os.Stderr) })
}

func FuzzFUReassembler(f *testing.F) {
	f.Add(joinPackets([][]byte{{0x1c, 0x80, 1, 2}, {0x1c, 0x00, 3}, {0x1c, 0x40, 4}}))
	f.Add(joinPackets([][]byte{{0x00, 1, 2, 3}, {0x1c, 0x40, 4}, {0x7c, 0xc0, 9}}))
	f.Fuzz(func(t *testing.T, b []byte) {
		var r fuReassembler
		var buf []byte // the reference model's fragment buffer
		for _, p := range splitPackets(b) {
			got, err := r.unmarshal(p)
			if err != nil {
				continue
			}
			var want []byte
			if isFragmented(p[0]) {
				buf = append(buf, p[2:]...)
				if p[1]&fuEnd == 0 {
					if len(got) != 0 {
						t.Fatalf("blob before the end fragment")
					}
					continue
				}
				want, buf = buf, nil
			} else {
				want = p[1:]
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("blob %x, want %x", got, want)
			}
		}
	})
}

// newFuzzDecoder: kind 0 share (keyed as the committed capture), 1 video,
// 2 audio (keyed with the synthetic key and nonce of the round-trip tests).
func newFuzzDecoder(kind int, shareKey, shareNonce []byte, sender int) *ZoomRtpDecoder {
	var d *ZoomRtpDecoder
	switch kind {
	case 0:
		d = NewZoomRtpDecoder(STREAM_TYPE_SCREENSHARE)
		d.ParticipantRoster.SetSharedMeetingKey(shareKey)
		d.ParticipantRoster.AddParticipant(sender, shareNonce)
	case 1:
		d = NewZoomRtpDecoder(STREAM_TYPE_VIDEO)
		d.ParticipantRoster.SetSharedMeetingKey(fuzzKey)
		d.ParticipantRoster.AddParticipant(fuzzUserID, fuzzNonce)
	default:
		d = NewZoomRtpDecoder(STREAM_TYPE_AUDIO)
		d.ParticipantRoster.SetSharedMeetingKey(fuzzKey)
		d.ParticipantRoster.AddParticipant(fuzzUserID, fuzzNonce)
	}
	return d
}

// Arbitrary RTP packets into a keyed decoder: no panics. Seeds: the
// committed share capture, and what the packetizers send.
func FuzzDecode(f *testing.F) {
	quietLog(f)
	key, nonce, sender, pkts := shareCapture(f, "testdata/share_text.jsonl")
	f.Add(uint8(0), joinPackets(pkts))
	vp, _ := NewVideoPacketizer(uint32(fuzzUserID+2), fuzzKey, fuzzNonce)
	var video [][]byte
	for i, n := range []int{50, 2500} {
		msgs, err := vp.Packetize(bytes.Repeat([]byte{byte(i + 1)}, n), VideoFrameMeta{Timestamp: uint32(1000 + 3000*i), Key: i == 0})
		if err != nil {
			f.Fatal(err)
		}
		for _, m := range msgs {
			video = append(video, m[4:])
		}
	}
	f.Add(uint8(1), joinPackets(video))
	ap, _ := NewAudioPacketizer(uint32(fuzzUserID+1), fuzzKey, fuzzNonce)
	var audio [][]byte
	for i := 0; i < 3; i++ {
		m, err := ap.Packetize([]byte{0x78, byte(i), 1, 2}, 960, time.Unix(100, int64(i)*20e6))
		if err != nil {
			f.Fatal(err)
		}
		audio = append(audio, m[23:])
	}
	f.Add(uint8(2), joinPackets(audio))
	f.Fuzz(func(t *testing.T, kind uint8, b []byte) {
		d := newFuzzDecoder(int(kind%3), key, nonce, sender)
		for _, p := range splitPackets(b) {
			if pionPanics(p) {
				continue // a pion/rtp v1.7.13 bug, reported separately
			}
			d.Decode(p)
		}
		d.KeyframeRequests(time.Unix(1000, 0))
	})
}

// pionPanics: pion/rtp's Header.Unmarshal (v1.7.13) panics on some
// malformed header extensions.
func pionPanics(b []byte) (panics bool) {
	defer func() {
		if recover() != nil {
			panics = true
		}
	}()
	var p pionrtp.Packet
	p.Unmarshal(b)
	return false
}

// fuzzFrames builds up to 4 frames from fuzzer bytes: sizes from the first
// bytes, contents from the rest (repeated as needed).
func fuzzFrames(sizes []uint16, data []byte, max int) [][]byte {
	if len(data) == 0 {
		data = []byte{0}
	}
	var frames [][]byte
	off := 0
	for _, s := range sizes {
		n := int(s)%max + 1
		fr := make([]byte, n)
		for i := range fr {
			fr[i] = data[(off+i)%len(data)]
		}
		off += n
		frames = append(frames, fr)
	}
	return frames
}

// Video packetizer -> decoder reproduces the frames.
func FuzzVideoRoundTrip(f *testing.F) {
	quietLog(f)
	f.Add(uint16(4000), uint16(300), uint16(9000), uint16(50), []byte{0, 0, 0, 1, 0x65, 1, 2, 3}, uint8(0))
	f.Add(uint16(1), uint16(1150), uint16(1151), uint16(65535), []byte{0x1c, 0x80}, uint8(5))
	f.Fuzz(func(t *testing.T, s0, s1, s2, s3 uint16, data []byte, minPkts uint8) {
		frames := fuzzFrames([]uint16{s0, s1, s2, s3}, data, 40000)
		p, err := NewVideoPacketizer(uint32(fuzzUserID+2), fuzzKey, fuzzNonce)
		if err != nil {
			t.Fatal(err)
		}
		d := newFuzzDecoder(1, nil, nil, 0)
		var got [][]byte
		send := func(i int, fr []byte) {
			msgs, err := p.Packetize(fr, VideoFrameMeta{Timestamp: uint32(1000 + i*3000), Key: i == 0, Current: uint16(5 * i), Reference: uint16(5 * (i - 1)), MinPackets: int(minPkts % 8)})
			if err != nil {
				t.Fatalf("frame %d (%d bytes): %v", i, len(fr), err)
			}
			for _, m := range msgs {
				samples, err := d.Decode(m[4:])
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				for _, s := range samples {
					got = append(got, s.Data)
				}
			}
		}
		for i, fr := range frames {
			send(i, fr)
		}
		send(len(frames), []byte{0, 0, 0, 1, 0x41, 0xff}) // flushes the last
		if len(got) < len(frames) {
			t.Fatalf("%d frames back of %d (sizes %d %d %d %d)", len(got), len(frames), len(frames[0]), len(frames[1]), len(frames[2]), len(frames[3]))
		}
		for i := range frames {
			if !bytes.Equal(got[i], frames[i]) {
				t.Fatalf("frame %d differs (%d bytes, got %d)", i, len(frames[i]), len(got[i]))
			}
		}
	})
}

// Share packetizer -> decoder reproduces the frames.
func FuzzShareRoundTrip(f *testing.F) {
	quietLog(f)
	key, nonce, sender, _ := shareCapture(f, "testdata/share_text.jsonl")
	f.Add(uint16(4000), uint16(300), uint16(9000), uint16(50), []byte{0, 0, 0, 1, 0x65, 1, 2, 3}, true)
	f.Add(uint16(993), uint16(994), uint16(995), uint16(65535), []byte{0x1c, 0x80}, false)
	f.Fuzz(func(t *testing.T, s0, s1, s2, s3 uint16, data []byte, key0 bool) {
		frames := fuzzFrames([]uint16{s0, s1, s2, s3}, data, 40000)
		p, err := NewSharePacketizer(uint32(sender), key, nonce)
		if err != nil {
			t.Fatal(err)
		}
		d := newFuzzDecoder(0, key, nonce, sender)
		var got [][]byte
		send := func(i int, fr []byte) {
			msgs, err := p.Packetize(fr, ShareFrameMeta{Timestamp: uint32(1000 + i*3000), Key: i == 0 && key0, Current: uint16(i + 1), Previous: uint16(i), Base: 1, Width: 1280, Height: 720})
			if err != nil {
				t.Fatalf("frame %d (%d bytes): %v", i, len(fr), err)
			}
			for _, m := range msgs {
				samples, err := d.Decode(m[4:])
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				for _, s := range samples {
					got = append(got, s.Data)
				}
			}
		}
		for i, fr := range frames {
			send(i, fr)
		}
		send(len(frames), []byte{0, 0, 0, 1, 0x41, 0xff})
		if len(got) < len(frames) {
			t.Fatalf("%d frames back of %d", len(got), len(frames))
		}
		for i := range frames {
			if !bytes.Equal(got[i], frames[i]) {
				t.Fatalf("frame %d differs (%d bytes, got %d)", i, len(frames[i]), len(got[i]))
			}
		}
	})
}

// Audio packetizer -> decoder reproduces the Opus packets.
func FuzzAudioRoundTrip(f *testing.F) {
	quietLog(f)
	f.Add([]byte{0x78, 1, 2, 3, 4, 5, 6, 7, 8, 9}, uint8(3), uint16(960))
	f.Add(bytes.Repeat([]byte{0xfc, 0xff}, 300), uint8(1), uint16(1))
	f.Fuzz(func(t *testing.T, data []byte, cut uint8, samples uint16) {
		if len(data) == 0 || len(data) > 4000 {
			return
		}
		// the data in up to 8 packets, cut every `cut` bytes
		n := int(cut)%len(data) + 1
		var pkts [][]byte
		for i := 0; i < len(data) && len(pkts) < 8; i += n {
			pkts = append(pkts, data[i:min(i+n, len(data))])
		}
		p, err := NewAudioPacketizer(uint32(fuzzUserID+1), fuzzKey, fuzzNonce)
		if err != nil {
			t.Fatal(err)
		}
		d := newFuzzDecoder(2, nil, nil, 0)
		t0 := time.Unix(100, 0)
		var got [][]byte
		for i := 0; i < len(pkts)+AudioMaxLatePackets+2; i++ {
			opus := []byte{0xaa, byte(i)}
			if i < len(pkts) {
				opus = pkts[i]
			}
			msg, err := p.Packetize(opus, int(samples), t0.Add(time.Duration(i)*20*time.Millisecond))
			if err != nil {
				t.Fatalf("packet %d (%d bytes): %v", i, len(opus), err)
			}
			out, err := d.Decode(msg[23:])
			if err != nil {
				t.Fatalf("packet %d: %v", i, err)
			}
			for _, s := range out {
				got = append(got, s.Data)
			}
		}
		if len(got) < len(pkts) {
			t.Fatalf("%d packets back of %d", len(got), len(pkts))
		}
		for i := range pkts {
			if !bytes.Equal(got[i], pkts[i]) {
				t.Fatalf("packet %d: %x, want %x", i, got[i], pkts[i])
			}
		}
	})
}
