package rtp

import (
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v3/pkg/media"
)

const (
	// VideoClockRate is the RTP clock of Zoom video.
	VideoClockRate = 90000
	// VideoMaxFrameDelay is how long (in RTP time) an incomplete frame may hold
	// back newer complete frames before it is given up on.
	VideoMaxFrameDelay = VideoClockRate / 2
	// VideoRestartJump is how far (in RTP time) a packet may lie before the
	// last emitted frame before it is taken as a restarted stream rather than
	// a late packet. When a screen share is stopped and started again Zoom
	// keeps the SSRC but restarts the sequence numbers and timestamps.
	VideoRestartJump = 10 * VideoClockRate
)

// FrameAssembler turns Zoom video RTP packets into frames.
//
// Unlike pion's sample builder it doesn't need sequence numbers to be
// contiguous across frames: Zoom's server skips the packets of layers it
// doesn't forward, so gaps between frames are normal. A frame is the set of
// packets sharing an RTP timestamp; it is complete once it has its first
// packet (FU-A start or single NAL), its last packet (FU-A end or single)
// and every sequence number in between. Frames are emitted in timestamp
// order; an incomplete frame is dropped once a newer frame is more than
// VideoMaxFrameDelay ahead of it. A packet more than VideoRestartJump before
// the last emitted frame starts over (see Restarts).
type FrameAssembler struct {
	newDepacketizer func() rtp.Depacketizer

	pending     map[uint32]*pendingFrame
	lastEmitted uint32
	emitted     bool

	// DroppedFrames counts incomplete or undecryptable frames given up on.
	DroppedFrames int
	// LatePackets counts packets that arrived after their frame was emitted or dropped.
	LatePackets int
	// Restarts counts timestamp jumps backwards that were taken as a new stream.
	Restarts         int
	droppedSinceLast uint16
}

type pendingFrame struct {
	ts      uint32
	packets map[uint16]*rtp.Packet
}

// NewFrameAssembler creates an assembler. newDepacketizer is called once per
// frame, so a failed frame can't leave partial state behind for the next.
func NewFrameAssembler(newDepacketizer func() rtp.Depacketizer) *FrameAssembler {
	return &FrameAssembler{newDepacketizer: newDepacketizer, pending: map[uint32]*pendingFrame{}}
}

// Push adds a packet and returns the frames that became ready, oldest first.
func (a *FrameAssembler) Push(p *rtp.Packet) []*media.Sample {
	if len(p.Payload) < 2 {
		return nil
	}
	if a.emitted && !tsBefore(a.lastEmitted, p.Timestamp) {
		if a.lastEmitted-p.Timestamp <= VideoRestartJump {
			a.LatePackets++
			return nil
		}
		// The stream restarted: forget the old frames and timeline.
		a.Restarts++
		for range a.pending {
			a.drop()
		}
		a.pending = map[uint32]*pendingFrame{}
		a.emitted = false
	}
	f := a.pending[p.Timestamp]
	if f == nil {
		f = &pendingFrame{ts: p.Timestamp, packets: map[uint16]*rtp.Packet{}}
		a.pending[p.Timestamp] = f
	}
	f.packets[p.SequenceNumber] = p

	var out []*media.Sample
	for {
		oldest, newest := a.oldestAndNewest()
		if oldest == nil {
			break
		}
		if seqs, ok := oldest.complete(); ok {
			delete(a.pending, oldest.ts)
			a.markEmitted(oldest.ts)
			if s := a.build(oldest, seqs); s != nil {
				out = append(out, s)
			}
			continue
		}
		if newest.ts-oldest.ts > VideoMaxFrameDelay && tsBefore(oldest.ts, newest.ts) {
			delete(a.pending, oldest.ts)
			a.markEmitted(oldest.ts)
			a.drop()
			continue
		}
		break
	}
	return out
}

func (a *FrameAssembler) build(f *pendingFrame, seqs []uint16) *media.Sample {
	depacketizer := a.newDepacketizer()
	var data []byte
	for _, seq := range seqs {
		chunk, err := depacketizer.Unmarshal(f.packets[seq].Payload)
		if err != nil {
			a.drop()
			return nil
		}
		data = append(data, chunk...)
	}
	if len(data) == 0 {
		a.drop()
		return nil
	}
	s := &media.Sample{Data: data, PacketTimestamp: f.ts, PrevDroppedPackets: a.droppedSinceLast}
	a.droppedSinceLast = 0
	return s
}

func (a *FrameAssembler) drop() {
	a.DroppedFrames++
	a.droppedSinceLast++
}

func (a *FrameAssembler) markEmitted(ts uint32) {
	a.lastEmitted, a.emitted = ts, true
}

func (a *FrameAssembler) oldestAndNewest() (oldest, newest *pendingFrame) {
	for _, f := range a.pending {
		if oldest == nil || tsBefore(f.ts, oldest.ts) {
			oldest = f
		}
		if newest == nil || tsBefore(newest.ts, f.ts) {
			newest = f
		}
	}
	return oldest, newest
}

// complete reports whether the frame runs contiguously from a head packet to
// a tail packet, returning its sequence numbers in order.
func (f *pendingFrame) complete() ([]uint16, bool) {
	var head, tail uint16
	haveHead, haveTail := false, false
	for seq, p := range f.packets {
		if isHead(p.Payload) && (!haveHead || seqBefore(seq, head)) {
			head, haveHead = seq, true
		}
		if isTail(p.Payload) && (!haveTail || seqBefore(tail, seq)) {
			tail, haveTail = seq, true
		}
	}
	if !haveHead || !haveTail || seqBefore(tail, head) {
		return nil, false
	}
	seqs := make([]uint16, 0, int(tail-head)+1)
	for seq := head; ; seq++ {
		if f.packets[seq] == nil {
			return nil, false
		}
		seqs = append(seqs, seq)
		if seq == tail {
			break
		}
	}
	return seqs, true
}

// Zoom video payloads are either a single NAL (first byte 0x00) or FU-A.
func isHead(pl []byte) bool {
	return pl[0] == 0 || (pl[0]&0x1f == fuA && pl[1]&fuStart != 0)
}

func isTail(pl []byte) bool {
	return pl[0] == 0 || (pl[0]&0x1f == fuA && pl[1]&fuEnd != 0)
}

func tsBefore(a, b uint32) bool { return int32(a-b) < 0 }

func seqBefore(a, b uint16) bool { return int16(a-b) < 0 }
