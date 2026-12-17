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
)

// ShareSender shares our screen: a media.PacketSink for H.264 access units
// (e.g. from ffmpeg.NewH264Encoder), written to the screen-share streams'
// upstream websocket as Zoom's own share encoder writes them (see
// rtp.SharePacketizer). Zoom's share decoder reads plain H.264 (it was
// checked bit-exact offline), so no screen-content macroblocks are needed.
//
// Start sharing with ZoomSession.SetShareStatus(true, false); the server
// answers with the SSRC to send on (SharingAssignedSendingSsrcResponse).
type ShareSender struct {
	streams *ZoomStreams
	mu      sync.Mutex
	p       *rtp.SharePacketizer
	ts0     uint32
	started bool
	pts0    time.Duration
	frame   uint16
	base    uint16
	w, h    int
	closed  bool

	// OnKeyframeRequest, if set, is called when a viewer asks for a keyframe
	// (wire it to ffmpeg.H264Encoder.RequestKeyframe).
	OnKeyframeRequest func()
	// OnSubscription, if set, is called when what viewers want changes:
	// -1 no one watches, 0 a low rate is enough (Zoom's own sharer
	// captures 1 fps then), 1-4 the normal rate. See Subscription.
	OnSubscription func(level int)
}

// ShareSender returns a sender on the SSRC the server assigned. The sharing
// key must be set (SetSharedMeetingKey) first.
func (streams *ZoomStreams) ShareSender(ssrc uint32) (*ShareSender, error) {
	if streams.kind != media.Share {
		return nil, errors.New("zoom: ShareSender needs screen-share streams")
	}
	key, err := streams.decoder.ParticipantRoster.GetSharedMeetingKey()
	if err != nil {
		return nil, errors.New("zoom: ShareSender: no sharing key yet")
	}
	nonce, err := ZoomEscapedBase64Decode(streams.session.JoinInfo.ZoomID)
	if err != nil {
		return nil, err
	}
	p, err := rtp.NewSharePacketizer(ssrc, key, nonce)
	if err != nil {
		return nil, err
	}
	var r [4]byte
	rand.Read(r[:])
	s := &ShareSender{streams: streams, p: p, ts0: binary.BigEndian.Uint32(r[:])}
	streams.mu.Lock()
	streams.shareSender = s
	streams.mu.Unlock()
	return s, nil
}

// Subscription is the current level (see OnSubscription), or -2 before the
// server has said.
func (s *ShareSender) Subscription() int {
	s.streams.mu.Lock()
	defer s.streams.mu.Unlock()
	return s.streams.sendLevel
}

// WritePacket sends one H.264 access unit of the shared screen.
func (s *ShareSender) WritePacket(pkt *media.Packet) error {
	if pkt.Codec != media.H264 {
		return errors.New("zoom: ShareSender sends H.264 only")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return media.ErrClosed
	}
	if !s.started {
		s.started, s.pts0 = true, pkt.PTS
	}
	if pkt.Width > 0 {
		s.w, s.h = pkt.Width, pkt.Height
	}
	ts := s.ts0 + uint32(int64(pkt.PTS-s.pts0)*90000/int64(time.Second))
	prev := s.frame
	s.frame += 5
	if pkt.Keyframe {
		s.base, prev = s.frame, s.frame
	}
	session := s.streams.ownShareSession(s.p.SSRC)
	if session == 0 {
		session = 1 // not told yet: the first share of a meeting is 1
	}
	msgs, err := s.p.Packetize(pkt.Data, rtp.ShareFrameMeta{Timestamp: ts, Key: pkt.Keyframe, Current: s.frame, Previous: prev, Base: s.base,
		Width: uint16(s.w), Height: uint16(s.h), Session: uint8(session)})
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

// Close stops sending (the streams stay open; end the share with
// ZoomSession.SetShareStatus(false, false)).
func (s *ShareSender) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// shareControl handles keyframe requests for our own share
// ([0x21][3][ssrc:u32le]..., see rtp.KeyframeTracker).
func (streams *ZoomStreams) shareControl(p []byte) bool {
	if len(p) < 8 || p[0] != 0x21 {
		return false
	}
	streams.mu.Lock()
	s := streams.shareSender
	streams.mu.Unlock()
	if s == nil || binary.LittleEndian.Uint32(p[4:8]) != s.p.SSRC {
		return false
	}
	log.Printf("share: keyframe requested for our share")
	if f := s.OnKeyframeRequest; f != nil {
		f()
	}
	return true
}
