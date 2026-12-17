package rtp

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp/ext"
)

func frameInfo(cur, prev, base uint16, key bool) *ext.RtpExtFrameInfo {
	return &ext.RtpExtFrameInfo{Version: 2, Base: key, Required: key, CurrentFrame: cur, PreviousFrame: prev, BaseFrame: base}
}

// Zoom's own share decoder, fed a live capture without its keyframes, sent
// 21311900 03100001 00 12a5 01 000000000000 first (bytes 1-3 are not set by
// Zoom), then the same with the newest frame id and 00 about once a second.
func TestScreenShareKeyframeRequestMatchesZoom(t *testing.T) {
	tr := NewScreenShareKeyframeTracker(16781315)
	t0 := time.Unix(0, 0)
	if r := tr.Request(t0); r != nil {
		t.Fatalf("request before any packet: %x", r)
	}
	// P frames whose reference (0x12a5, the lost keyframe) never arrived.
	tr.ObservePacket(frameInfo(0x12a5, 0x12a5, 0x12a5, true))
	for _, cur := range []uint16{0x12aa, 0x12af} {
		info := frameInfo(cur, cur-5, 0x12a5, false)
		tr.ObservePacket(info)
		if tr.ObserveFrame(info) {
			t.Fatalf("frame %x decodable without its reference", cur)
		}
	}
	got := tr.Request(t0) // names the missing reference, 0x12a5
	want, _ := hex.DecodeString("21000000031000010012a501000000000000")
	if !bytes.Equal(got, want) {
		t.Fatalf("first request %x, want %x", got, want)
	}
	if r := tr.Request(t0.Add(500 * time.Millisecond)); r != nil {
		t.Fatalf("repeated after 0.5s: %x", r)
	}
	tr.ObservePacket(frameInfo(0x12d2, 0x12cd, 0x12a5, false))
	got = tr.Request(t0.Add(time.Second))
	want, _ = hex.DecodeString("21000000031000010012d200000000000000")
	if !bytes.Equal(got, want) {
		t.Fatalf("second request %x, want %x", got, want)
	}
	// A keyframe ends the outage; frames referring to it decode.
	key := frameInfo(0x1300, 0x1300, 0x1300, true)
	tr.ObservePacket(key)
	if !tr.ObserveFrame(key) || tr.Broken() {
		t.Fatal("keyframe not decodable")
	}
	next := frameInfo(0x1305, 0x1300, 0x1300, false)
	if !tr.ObserveFrame(next) {
		t.Fatal("frame after keyframe not decodable")
	}
	if r := tr.Request(t0.Add(5 * time.Second)); r != nil {
		t.Fatalf("request while decodable: %x", r)
	}
	// A lost frame breaks the chain again; the next request is a "first" one
	// naming the lost frame (0x130a).
	lost := frameInfo(0x130f, 0x130a, 0x1300, false)
	tr.ObservePacket(lost)
	if tr.ObserveFrame(lost) {
		t.Fatal("frame after a lost one decodable")
	}
	if r := tr.Request(t0.Add(6 * time.Second)); r == nil || r[11] != 1 || r[9] != 0x13 || r[10] != 0x0a {
		t.Fatalf("request after new loss: %x", r)
	}
}

// A frame that starts a new base while referring to its predecessor (seen live:
// flags 0x24, current == base, previous = the frame before) is decodable when
// its predecessor is.
func TestScreenShareKeyframeTrackerNewBase(t *testing.T) {
	tr := NewScreenShareKeyframeTracker(1)
	tr.ObserveFrame(frameInfo(0x12a5, 0x12a5, 0x12a5, true))
	tr.ObserveFrame(frameInfo(0x12be, 0x12a5, 0x12a5, false))
	if !tr.ObserveFrame(frameInfo(0x1421, 0x12be, 0x1421, false)) {
		t.Fatal("new-base frame not decodable")
	}
	if !tr.ObserveFrame(frameInfo(0x1426, 0x1421, 0x1421, false)) {
		t.Fatal("frame on new base not decodable")
	}
}
