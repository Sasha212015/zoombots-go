package rtp

import (
	"encoding/binary"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp/ext"
)

// ScreenShareKeyframeRequestInterval is how often Zoom's own share decoder
// repeats a keyframe request while it has no usable reference (about 1 s).
const ScreenShareKeyframeRequestInterval = time.Second

// VideoKeyframeRequestInterval is the same for camera video (about 250 ms).
const VideoKeyframeRequestInterval = 250 * time.Millisecond

// FrameRef is what a keyframe tracker needs to know about a frame: its id,
// the frames it refers to, and whether it is a keyframe.
type FrameRef struct {
	Current, Previous, Base uint16
	Key                     bool
}

// KeyframeTracker decides when a receiver needs a keyframe, the way Zoom's
// decoder does, and builds the request it sends on the stream's (downstream)
// websocket.
//
// Every frame carries a frame-info extension with its id and the frames it
// refers to. A frame can be decoded if it is a keyframe or if the frames it
// refers to could be decoded. As soon as one can't, the stream is broken
// until the next keyframe, and a request is due every interval.
//
// The requests, as Zoom's decoders (video.mtsimd.wasm / video.simd.wasm, SDK
// 6.10.0) send them, are
//
//	screen share (18 bytes): [0x21][3 bytes, not set by Zoom][ssrc:u32le][0x00][frame id:u16be][first:u8][6 zero bytes]
//	camera video (14 bytes): [0x11][3 bytes, not set by Zoom][ssrc:u32le][0x00][frame id:u16be][0x00][2 zero bytes]
//
// On the first request of an outage the frame id is the missing reference;
// repeats carry the id of the newest frame received. Screen share marks the
// first request with first = 1; camera video doesn't. Zoom's server
// forwards the request to the sender, which sends an IDR.
type KeyframeTracker struct {
	ssrc       uint32
	kind       byte
	size       int
	markFirst  bool
	interval   time.Duration
	decodable  map[uint16]bool
	order      []uint16
	latest     uint16
	haveLatest bool
	missing    uint16
	hasMissing bool
	broken     bool
	requested  int
	last       time.Time
}

const keyframeTrackerHistory = 256

// NewScreenShareKeyframeTracker returns a tracker for the share stream ssrc.
func NewScreenShareKeyframeTracker(ssrc uint32) *KeyframeTracker {
	return &KeyframeTracker{ssrc: ssrc, kind: 0x21, size: 18, markFirst: true, interval: ScreenShareKeyframeRequestInterval, decodable: map[uint16]bool{}, broken: true}
}

// NewVideoKeyframeTracker returns a tracker for the camera stream ssrc.
func NewVideoKeyframeTracker(ssrc uint32) *KeyframeTracker {
	return &KeyframeTracker{ssrc: ssrc, kind: 0x11, size: 14, interval: VideoKeyframeRequestInterval, decodable: map[uint16]bool{}, broken: true}
}

// ShareFrameRef reads a screen-share frame-info extension: keyframes have
// the Base and Required flags.
func ShareFrameRef(info *ext.RtpExtFrameInfo) FrameRef {
	return FrameRef{Current: info.CurrentFrame, Previous: info.PreviousFrame, Base: info.BaseFrame, Key: info.Base && info.Required}
}

// VideoFrameRef reads a camera frame-info extension; key says whether the
// frame is an IDR (the extension doesn't).
func VideoFrameRef(info *ext.RtpExtVideoFrame, key bool) FrameRef {
	return FrameRef{Current: info.CurrentFrame, Previous: info.ReferenceFrame, Base: info.CurrentFrame, Key: key}
}

// ObservePacket records the frame id of a received packet (screen share).
func (t *KeyframeTracker) ObservePacket(info *ext.RtpExtFrameInfo) {
	if info != nil {
		t.ObservePacketID(info.CurrentFrame)
	}
}

// ObservePacketID records the frame id of a received packet.
func (t *KeyframeTracker) ObservePacketID(id uint16) {
	t.latest, t.haveLatest = id, true
}

// ObserveFrame records a complete screen-share frame and reports whether it
// can be decoded.
func (t *KeyframeTracker) ObserveFrame(info *ext.RtpExtFrameInfo) bool {
	if info == nil {
		return !t.broken
	}
	return t.ObserveFrameRef(ShareFrameRef(info))
}

// ObserveFrameRef records a complete frame and reports whether it can be decoded.
func (t *KeyframeTracker) ObserveFrameRef(f FrameRef) bool {
	ok := f.Key ||
		(f.Previous != f.Current && t.decodable[f.Previous] && (f.Base == f.Current || t.decodable[f.Base]))
	t.remember(f.Current, ok)
	if ok {
		if t.broken {
			t.broken, t.requested, t.hasMissing = false, 0, false
		}
	} else {
		if t.requested == 0 && !t.hasMissing {
			t.missing = f.Previous
			if f.Base != f.Current && !t.decodable[f.Base] {
				t.missing = f.Base
			}
			t.hasMissing = true
		}
		t.broken = true
	}
	return ok
}

// Broken reports whether the receiver is waiting for a keyframe.
func (t *KeyframeTracker) Broken() bool { return t.broken }

// Request returns the keyframe request to send now, or nil if none is due.
func (t *KeyframeTracker) Request(now time.Time) []byte {
	if !t.broken || !t.haveLatest || (t.requested > 0 && now.Sub(t.last) < t.interval) {
		return nil
	}
	msg := make([]byte, t.size)
	msg[0] = t.kind
	binary.LittleEndian.PutUint32(msg[4:8], t.ssrc)
	id := t.latest
	if t.requested == 0 {
		if t.markFirst {
			msg[11] = 1
		}
		if t.hasMissing {
			id = t.missing
		}
	}
	binary.BigEndian.PutUint16(msg[9:11], id)
	t.requested++
	t.last = now
	return msg
}

func (t *KeyframeTracker) remember(id uint16, ok bool) {
	if _, seen := t.decodable[id]; !seen {
		t.order = append(t.order, id)
		if len(t.order) > keyframeTrackerHistory {
			delete(t.decodable, t.order[0])
			t.order = t.order[1:]
		}
	}
	t.decodable[id] = ok
}
