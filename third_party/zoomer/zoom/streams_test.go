package zoom

import (
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
	pionmedia "github.com/pion/webrtc/v3/pkg/media"
)

func rtpHeader(ssrc, ts uint32) []byte {
	b := make([]byte, 12)
	b[0] = 0x80
	binary.BigEndian.PutUint32(b[4:], ts)
	binary.BigEndian.PutUint32(b[8:], ssrc)
	return b
}

// Frames leave the audio jitter buffer when the next packet arrives, which
// after silence suppression can be seconds later. Their PTS must come from
// when their own packet arrived.
func TestStreamsStampFramesWithTheirOwnArrival(t *testing.T) {
	var got []*media.Packet
	st := &ZoomStreams{kind: media.Audio, codec: media.Opus, rate: 48000, timeline: media.NewTimeline(),
		arrivals: map[arrivalKey]time.Time{},
		sink:     media.PacketFunc(func(p *media.Packet) error { got = append(got, p); return nil })}
	t0 := time.Unix(100, 0)
	ssrc := uint32(0x01000401)
	st.arrived(rtpHeader(ssrc, 1000), t0)
	st.arrived(rtpHeader(ssrc, 1960), t0.Add(20*time.Millisecond))
	// 5 s of silence: the next packet releases both.
	later := t0.Add(5 * time.Second)
	st.arrived(rtpHeader(ssrc, 1960+5*48000), later)
	st.write([]*rtp.Sample{
		{Sample: pionmedia.Sample{Data: []byte{1}, PacketTimestamp: 1000}, SSRC: ssrc},
		{Sample: pionmedia.Sample{Data: []byte{2}, PacketTimestamp: 1960}, SSRC: ssrc},
	}, later)
	if len(got) != 2 || got[0].PTS != 0 || got[1].PTS != 20*time.Millisecond {
		t.Fatalf("PTS %v %v, want 0s 20ms", got[0].PTS, got[1].PTS)
	}
	if got[0].UserID != 0x01000400 || got[0].Kind != media.Audio || !got[1].Arrival.Equal(t0.Add(20*time.Millisecond)) {
		t.Fatalf("packet %+v", got[1])
	}
}

func TestHasIDR(t *testing.T) {
	if !hasIDR([]byte{0, 0, 0, 1, 0x67, 1, 0, 0, 1, 0x65, 2}) || hasIDR([]byte{0, 0, 0, 1, 0x41, 1}) {
		t.Fatal("hasIDR")
	}
}

// Packets carry the share session Zoom announced (live capture bytes).
func TestStreamsShareSession(t *testing.T) {
	var got []int
	st := &ZoomStreams{kind: media.Share, codec: media.ZoomShare, rate: 90000, timeline: media.NewTimeline(),
		arrivals: map[arrivalKey]time.Time{}, sessions: map[uint32]int{},
		sink: media.PacketFunc(func(p *media.Packet) error { got = append(got, p.Session); return nil })}
	msg := func(h string) []byte { b, _ := hex.DecodeString(h); return b }
	frame := []*rtp.Sample{{Sample: pionmedia.Sample{Data: []byte{0, 0, 1, 0x65}, PacketTimestamp: 1}, SSRC: 0x01000403}}
	st.shareMessage(msg("1f000000030400010200000000000000"))
	st.write(frame, time.Unix(1, 0))
	st.shareMessage(msg("2000000003040001"))
	st.shareMessage(msg("1f000000030400010300000000000000"))
	st.write(frame, time.Unix(2, 0))
	if len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Fatalf("sessions %v, want [2 3]", got)
	}
}

func TestOpusSamples(t *testing.T) {
	for _, c := range []struct {
		toc  []byte
		want int
	}{
		{[]byte{0x78}, 960},        // config 15 (hybrid 20 ms), 1 frame
		{[]byte{0x08}, 960},        // SILK 20 ms
		{[]byte{0xf8}, 960},        // CELT 20 ms
		{[]byte{0xf9}, 1920},       // 2 frames
		{[]byte{0xfb, 0x03}, 2880}, // 3 frames, code 3
		{[]byte{0x18}, 2880},       // SILK 60 ms
	} {
		if got := opusSamples(c.toc); got != c.want {
			t.Errorf("toc %x: %d, want %d", c.toc, got, c.want)
		}
	}
}

// Our own share's session: the upload socket's SHARE_SEND_SESSION first,
// then a "share started" for our SSRC, else unknown (0).
func TestOwnShareSession(t *testing.T) {
	s := &ZoomStreams{sessions: map[uint32]int{}}
	if n := s.ownShareSession(7); n != 0 {
		t.Fatalf("unknown: %d", n)
	}
	s.sessions[7] = 2
	if n := s.ownShareSession(7); n != 2 {
		t.Fatalf("from share started: %d", n)
	}
	s.sendSession = 3
	if n := s.ownShareSession(7); n != 3 {
		t.Fatalf("from the upload socket: %d", n)
	}
}

// Keyframe requests for our camera: [0x11] for our SSRC, or [0x14] as the
// server forwards them on the upload socket; repeats within
// keyframeRequestGap make one keyframe.
func TestVideoKeyframeRequests(t *testing.T) {
	p, err := rtp.NewVideoPacketizer(0x01001c02, make([]byte, 32), make([]byte, 16))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	streams := &ZoomStreams{}
	streams.videoSender = &VideoSender{streams: streams, p: p, OnKeyframeRequest: func() { n++ }}
	fwd, _ := hex.DecodeString("140000000600000000001e000000")
	own, _ := hex.DecodeString("11000000021c0001000014000000")
	other, _ := hex.DecodeString("11000000031c0001000014000000")
	if !streams.videoControl(fwd, true) || n != 1 {
		t.Fatalf("forwarded request: %d keyframes", n)
	}
	streams.videoControl(fwd, true) // a repeat: answered by the same keyframe
	streams.videoControl(own, false)
	if n != 1 {
		t.Fatalf("repeats: %d keyframes", n)
	}
	if streams.videoControl(other, false) || streams.videoControl(fwd, false) {
		t.Fatal("took a request for another stream, or 0x14 on the download socket")
	}
	streams.videoSender.lastKeyReq = time.Time{}
	if !streams.videoControl(own, false) || n != 2 {
		t.Fatalf("own SSRC: %d keyframes", n)
	}
}

// The share subscription level, as Zoom's encoder reads 0x49 (and the
// values seen live: 1, then 4-6).
func TestShareSubscriptionLevel(t *testing.T) {
	msg := func(b8, b9, b10, b11 byte) []byte {
		return []byte{0x49, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, b8, b9, b10, b11, 0xff, 0xff, 0xff, 0xff}
	}
	for _, c := range []struct {
		p    []byte
		want int
	}{
		{msg(0, 0, 0, 0xff), -1}, {msg(1, 0, 0, 0), 0}, {msg(0, 1, 0, 0), 0}, {msg(0, 0, 1, 0), 0},
		{msg(0, 0, 2, 0), 1}, {msg(0, 0, 3, 0), 1}, {msg(0, 0, 4, 0), 2}, {msg(0, 0, 5, 0), 2}, {msg(0, 0, 6, 0), 2},
		{msg(0, 0, 8, 0), 3}, {msg(0, 0, 16, 0), 4}, {msg(0, 0, 128, 0), 4}, {[]byte{0x49, 0, 0, 0}, -1},
	} {
		if got := shareSubscriptionLevel(c.p); got != c.want {
			t.Errorf("% x: level %d, want %d", c.p, got, c.want)
		}
	}
}
