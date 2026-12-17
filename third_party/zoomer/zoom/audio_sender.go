package zoom

import (
	"errors"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
)

// AudioSender sends our audio to the meeting: a media.PacketSink for Opus
// packets (e.g. from libopus.NewEncoder), written to the audio streams'
// upstream websocket exactly as Zoom's own audio engine writes them (see
// rtp.AudioPacketizer). Write in real time, one packet per 20 ms. Others
// hear it once we have joined audio and are unmuted
// (ZoomSession.SetAudioMuted(false)).
type AudioSender struct {
	streams *ZoomStreams
	mu      sync.Mutex
	p       *rtp.AudioPacketizer
	started bool
	closed  bool
}

// AudioSender returns the sender of these (audio) streams. The meeting key
// must be set (SetSharedMeetingKey) first.
func (streams *ZoomStreams) AudioSender() (*AudioSender, error) {
	if streams.kind != media.Audio {
		return nil, errors.New("zoom: AudioSender needs audio streams")
	}
	key, err := streams.decoder.ParticipantRoster.GetSharedMeetingKey()
	if err != nil {
		return nil, errors.New("zoom: AudioSender: no meeting key yet")
	}
	nonce, err := ZoomEscapedBase64Decode(streams.session.JoinInfo.ZoomID)
	if err != nil {
		return nil, err
	}
	p, err := rtp.NewAudioPacketizer(uint32(streams.session.JoinInfo.UserID+1), key, nonce)
	if err != nil {
		return nil, err
	}
	return &AudioSender{streams: streams, p: p}, nil
}

// WritePacket sends one Opus packet.
func (s *AudioSender) WritePacket(pkt *media.Packet) error {
	if pkt.Codec != media.Opus {
		return errors.New("zoom: AudioSender sends Opus packets only")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return media.ErrClosed
	}
	if !s.started {
		if err := s.streams.writeSend(rtp.AudioStartCommand); err != nil {
			return err
		}
		s.started = true
	}
	msg, err := s.p.Packetize(pkt.Data, opusSamples(pkt.Data), time.Now())
	if err != nil {
		return err
	}
	return s.streams.writeSend(msg)
}

// Close stops sending (the streams stay open).
func (s *AudioSender) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// opusSamples returns the duration of an Opus packet at 48 kHz (RFC 6716 3.1).
func opusSamples(p []byte) int {
	if len(p) == 0 {
		return 960
	}
	config := p[0] >> 3
	var frame int // in 1/400 s
	switch {
	case config < 12:
		frame = []int{4, 8, 16, 24}[config%4]
	case config < 16:
		frame = []int{4, 8}[config%2]
	default:
		frame = []int{1, 2, 4, 8}[config%4]
	}
	frames := 1
	switch p[0] & 3 {
	case 1, 2:
		frames = 2
	case 3:
		if len(p) > 1 {
			frames = int(p[1] & 0x3f)
		}
	}
	// RFC 6716 3.2.5: at least one frame, at most 120 ms per packet.
	if frames < 1 {
		frames = 1
	}
	if n := frames * frame * 120; n < 5760 {
		return n
	}
	return 5760
}
