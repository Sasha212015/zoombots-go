package rtp

import (
	"encoding/hex"
	"testing"
)

// Malformed payloads are errors, not crashes; FU-A fragments join.
func TestFuReassembler(t *testing.T) {
	var r fuReassembler
	for _, bad := range [][]byte{{}, {0x00}, {0x1c, 0x80}, {0x05, 1, 2}, {0x1c, 0x40, 1}} {
		if _, err := r.unmarshal(bad); err == nil {
			t.Fatalf("%x: no error", bad)
		}
	}
	var d videoDepacketizer
	if d.IsPartitionHead([]byte{0x05, 0}) || d.IsPartitionTail(true, []byte{0x05, 0}) {
		t.Fatal("unknown payload taken as a frame boundary")
	}
	parts := [][]byte{{0x1c, 0x80, 1, 2}, {0x1c, 0x00, 3}, {0x1c, 0x40, 4}}
	var out []byte
	for i, p := range parts {
		b, err := r.unmarshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && len(b) != 0 {
			t.Fatalf("fragment %d: complete too early", i)
		}
		out = b
	}
	if string(out) != "\x01\x02\x03\x04" {
		t.Fatalf("joined %x", out)
	}
	if b, _ := r.unmarshal([]byte{0x00, 9}); string(b) != "\x09" {
		t.Fatalf("single %x", b)
	}
}

// A malformed header extension made pion/rtp 1.7 panic inside Decode (found
// by FuzzDecode); it is an error now.
func TestDecodeMalformedExtension(t *testing.T) {
	pkt, _ := hex.DecodeString("303030303030303030303030bede000130302b30")
	for _, st := range []StreamType{STREAM_TYPE_AUDIO, STREAM_TYPE_VIDEO, STREAM_TYPE_SCREENSHARE} {
		if _, err := NewZoomRtpDecoder(st).Decode(pkt); err == nil {
			t.Fatalf("stream type %v: no error", st)
		}
	}
}

// An SSRC is its participant's id (a multiple of 1024) plus the stream,
// also where that carries into the next decimal ten.
func TestRosterSSRC(t *testing.T) {
	r := NewParticipantRoster()
	r.AddParticipant(16785408, []byte("a"))
	r.AddParticipant(16784384, []byte("b"))
	for ssrc, want := range map[int]string{16785409: "a", 16785410: "a", 16785411: "a", 16784386: "b"} {
		if got, err := r.GetSecretNonceForSSRC(ssrc); err != nil || string(got) != want {
			t.Fatalf("ssrc %d: %q %v, want %q", ssrc, got, err, want)
		}
	}
	if _, err := r.GetSecretNonceForSSRC(16786434); err == nil {
		t.Fatal("ssrc of an unknown participant matched")
	}
}
