package rtp

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
)

// concatDepacketizer returns each fragment's content (after the FU-A or
// single-NAL header); enough to check which packets went into a frame.
type concatDepacketizer struct{}

func (concatDepacketizer) Unmarshal(p []byte) ([]byte, error) {
	if p[0] == 0 {
		return p[1:], nil
	}
	return p[2:], nil
}
func (concatDepacketizer) IsPartitionHead([]byte) bool       { return true }
func (concatDepacketizer) IsPartitionTail(bool, []byte) bool { return true }

func fu(seq uint16, ts uint32, start, end bool, body byte) *rtp.Packet {
	h := byte(0)
	if start {
		h |= fuStart
	}
	if end {
		h |= fuEnd
	}
	return &rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: ts, Marker: end}, Payload: []byte{fuA, h, body}}
}

func single(seq uint16, ts uint32, body byte) *rtp.Packet {
	return &rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: ts, Marker: true}, Payload: []byte{0, body}}
}

func newTestAssembler() *FrameAssembler {
	return NewFrameAssembler(func() rtp.Depacketizer { return concatDepacketizer{} })
}

func TestFrameAssemblerGapsBetweenFramesDontDelay(t *testing.T) {
	a := newTestAssembler()
	if out := a.Push(fu(100, 1000, true, false, 'a')); len(out) != 0 {
		t.Fatal("frame emitted before its end")
	}
	out := a.Push(fu(101, 1000, false, true, 'b'))
	if len(out) != 1 || string(out[0].Data) != "ab" || out[0].PacketTimestamp != 1000 {
		t.Fatalf("got %+v", out)
	}
	// Sequence jumps by 5 (a layer the server didn't forward): no waiting.
	out = a.Push(single(106, 4000, 'c'))
	if len(out) != 1 || string(out[0].Data) != "c" {
		t.Fatalf("frame after a sequence gap not emitted immediately: %+v", out)
	}
	if a.DroppedFrames != 0 {
		t.Fatalf("dropped %d", a.DroppedFrames)
	}
}

func TestFrameAssemblerReorderWithinFrame(t *testing.T) {
	a := newTestAssembler()
	a.Push(fu(12, 1000, false, true, 'c'))
	a.Push(fu(10, 1000, true, false, 'a'))
	out := a.Push(fu(11, 1000, false, false, 'b'))
	if len(out) != 1 || string(out[0].Data) != "abc" {
		t.Fatalf("got %+v", out)
	}
}

func TestFrameAssemblerDropsIncompleteFrameAfterDelay(t *testing.T) {
	a := newTestAssembler()
	// Frame 1000 is missing its middle packet (seq 11).
	a.Push(fu(10, 1000, true, false, 'a'))
	a.Push(fu(12, 1000, false, true, 'c'))
	// A newer complete frame within the delay is held behind it (order matters
	// for decoding, and seq 11 might still arrive).
	if out := a.Push(single(13, 1000+VideoMaxFrameDelay/2, 'd')); len(out) != 0 {
		t.Fatalf("emitted out of order: %+v", out)
	}
	// Once a frame is more than VideoMaxFrameDelay newer, give up on 1000.
	out := a.Push(single(14, 1000+VideoMaxFrameDelay+1, 'e'))
	var got []string
	for _, s := range out {
		got = append(got, string(s.Data))
	}
	if len(out) != 2 || got[0] != "d" || got[1] != "e" {
		t.Fatalf("got %v", got)
	}
	if a.DroppedFrames != 1 || out[0].PrevDroppedPackets != 1 || out[1].PrevDroppedPackets != 0 {
		t.Fatalf("dropped=%d prev=%d,%d", a.DroppedFrames, out[0].PrevDroppedPackets, out[1].PrevDroppedPackets)
	}
	// The missing packet finally arrives: its frame is gone, count it as late.
	if out := a.Push(fu(11, 1000, false, false, 'b')); len(out) != 0 || a.LatePackets != 1 {
		t.Fatalf("late packet: out=%v late=%d", out, a.LatePackets)
	}
}

func TestFrameAssemblerTimestampWrap(t *testing.T) {
	a := newTestAssembler()
	a.Push(single(1, 0xffffff00, 'a'))
	out := a.Push(single(2, 0x00000100, 'b'))
	if len(out) != 1 || !bytes.Equal(out[0].Data, []byte("b")) {
		t.Fatalf("got %+v", out)
	}
}

// A screen share that is stopped and started again keeps its SSRC but
// restarts sequence numbers and timestamps, here backwards by far more than a
// late packet could be.
func TestFrameAssemblerStreamRestart(t *testing.T) {
	a := newTestAssembler()
	a.Push(single(9530, 4108130954, 'a'))
	a.Push(fu(9531, 4108140954, true, false, 'x')) // incomplete, lost with the restart
	out := a.Push(single(61115, 3513255646, 'b'))
	if len(out) != 1 || !bytes.Equal(out[0].Data, []byte("b")) || a.Restarts != 1 || a.LatePackets != 0 || a.DroppedFrames != 1 {
		t.Fatalf("out=%+v restarts=%d late=%d dropped=%d", out, a.Restarts, a.LatePackets, a.DroppedFrames)
	}
	if out := a.Push(single(61116, 3513255646+9000, 'c')); len(out) != 1 {
		t.Fatalf("after restart: %+v", out)
	}
}
