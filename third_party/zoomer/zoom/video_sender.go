package zoom

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
	"github.com/gorilla/websocket"
)

// VideoSender sends our camera video to the meeting: a media.PacketSink for
// H.264 access units (e.g. from ffmpeg.NewH264Encoder), written to the
// video streams' upstream websocket exactly as Zoom's own video engine
// writes them (see rtp.VideoPacketizer), as one temporal and spatial
// layer. Others see it once our camera is on (ZoomSession.SetVideoMuted(false)).
type VideoSender struct {
	streams *ZoomStreams
	mu      sync.Mutex
	p       *rtp.VideoPacketizer
	ts0     uint32
	started bool
	pts0    time.Duration
	frame   uint16
	closed  bool

	// OnKeyframeRequest, if set, is called when a receiver asks for a
	// keyframe (wire it to ffmpeg.H264Encoder.RequestKeyframe), at most
	// every keyframeRequestGap.
	OnKeyframeRequest func()
	lastKeyReq        time.Time
}

// keyframeRequestGap: receivers repeat their requests (Zoom's every ~220 ms,
// in pairs) until a keyframe comes; one keyframe answers them all.
const keyframeRequestGap = 500 * time.Millisecond

// VideoSender returns the sender of these (camera video) streams. The
// meeting key must be set (SetSharedMeetingKey) first.
func (streams *ZoomStreams) VideoSender() (*VideoSender, error) {
	if streams.kind != media.Video {
		return nil, errors.New("zoom: VideoSender needs camera video streams")
	}
	key, err := streams.decoder.ParticipantRoster.GetSharedMeetingKey()
	if err != nil {
		return nil, errors.New("zoom: VideoSender: no meeting key yet")
	}
	nonce, err := ZoomEscapedBase64Decode(streams.session.JoinInfo.ZoomID)
	if err != nil {
		return nil, err
	}
	p, err := rtp.NewVideoPacketizer(uint32(streams.session.JoinInfo.UserID+2), key, nonce)
	if err != nil {
		return nil, err
	}
	var r [4]byte
	rand.Read(r[:])
	s := &VideoSender{streams: streams, p: p, ts0: binary.BigEndian.Uint32(r[:])}
	streams.mu.Lock()
	streams.videoSender = s
	streams.mu.Unlock()
	return s, nil
}

// WritePacket sends one H.264 access unit.
func (s *VideoSender) WritePacket(pkt *media.Packet) error {
	if pkt.Codec != media.H264 {
		return errors.New("zoom: VideoSender sends H.264 only")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return media.ErrClosed
	}
	if !s.started {
		s.started, s.pts0 = true, pkt.PTS
	}
	ts := s.ts0 + uint32(int64(pkt.PTS-s.pts0)*90000/int64(time.Second))
	prev := s.frame
	s.frame += 5
	ref := prev
	if pkt.Keyframe {
		ref = s.frame
	}
	msgs, err := s.p.Packetize(pkt.Data, rtp.VideoFrameMeta{Timestamp: ts, Key: pkt.Keyframe, Current: s.frame, Reference: ref})
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if err := s.streams.writeSend(m); err != nil {
			return err
		}
	}
	return nil
}

// keyframeRequested is called by the receive loop for a request naming us.
func (s *VideoSender) keyframeRequested() {
	s.mu.Lock()
	now := time.Now()
	if now.Sub(s.lastKeyReq) < keyframeRequestGap {
		s.mu.Unlock()
		return
	}
	s.lastKeyReq = now
	f := s.OnKeyframeRequest
	s.mu.Unlock()
	log.Printf("video: keyframe requested for our camera")
	if f != nil {
		f()
	}
}

// Close stops sending (the streams stay open).
func (s *VideoSender) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// writeSend writes one message to the upstream websocket.
func (streams *ZoomStreams) writeSend(msg []byte) error {
	streams.sendMu.Lock()
	defer streams.sendMu.Unlock()
	return streams.send.WriteMessage(websocket.BinaryMessage, msg)
}

// videoControl handles messages on the video socket addressed to our own
// camera: keyframe requests ([0x11][3][ssrc:u32le]..., as zoomer's own
// receivers send them, see rtp.KeyframeTracker).
//
// On the upload socket the server forwards viewers' requests to the sender
// as [0x14][3][06 00 00 00][00][frame:u16be][00 00 00] (seen live from
// Zoom's own client: in pairs every ~220 ms, naming frames we sent, until a
// keyframe arrives); fromUpload marks that socket.
func (streams *ZoomStreams) videoControl(p []byte, fromUpload bool) bool {
	streams.mu.Lock()
	s := streams.videoSender
	streams.mu.Unlock()
	switch {
	case s == nil:
		return false
	case fromUpload && len(p) >= 14 && p[0] == 0x14:
	case len(p) >= 8 && p[0] == 0x11 && binary.LittleEndian.Uint32(p[4:8]) == s.p.SSRC:
	default:
		return false
	}
	s.keyframeRequested()
	return true
}
