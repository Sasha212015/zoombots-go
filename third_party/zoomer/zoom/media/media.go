// Package media is the plumbing between zoomer's streams and whatever
// consumes them: types for encoded packets and decoded frames, the sink
// interfaces they flow into, and helpers to compose sinks.
//
// A stream (zoom.CreateZoom*Streams) writes every frame it receives, as a
// Packet, into one PacketSink. Sinks compose:
//
//	raw.NewH264File(path)                 // PacketSink: the stream as received
//	ffmpeg.NewDecoder(videoSink, audioSink) // PacketSink: decodes, feeds VideoSink/AudioSink
//	ffmpeg.NewMP4(path, opts)             // VideoSink + AudioSink: H.264 + AAC in MP4
//	media.NewWAV(path)                    // AudioSink
//	media.NewMixer(audioSink)             // AudioSink: mixes all sources into one
//	media.Tee(a, b, ...)                  // PacketSink fan-out
//	media.PerSource / PerUser / PerSession  // one sink per stream / participant / share session
//	media.Route(key, open)                // the same with your own key
//	media.NewAudioSwitch()                // AudioSink whose target can change (audio following a share)
//	media.VideoFunc(f), AudioFunc(f), PacketFunc(f) // your own code
//
// Every PTS is on one timeline per session (zoom.ZoomSession.Timeline), so
// audio and video of different streams and participants line up.
//
// Sinks may be shared by several streams, which write from their own
// goroutines; all sinks in zoomer's packages serialize their calls.
package media

import (
	"fmt"
	"time"
)

// Kind is what a stream carries.
type Kind int

const (
	Audio Kind = iota
	Video      // camera video
	Share      // screen share
)

func (k Kind) String() string {
	switch k {
	case Audio:
		return "audio"
	case Video:
		return "video"
	case Share:
		return "share"
	}
	return fmt.Sprintf("kind(%d)", int(k))
}

// Codec is the format of Packet.Data.
type Codec int

const (
	// Opus: one Opus packet, 48 kHz.
	Opus Codec = iota
	// H264: one Annex B access unit (camera video).
	H264
	// ZoomShare: one Annex B access unit of H.264 with Zoom's screen-content
	// macroblocks, which only the patched decoder in zoom/media/ffmpeg reads.
	ZoomShare
)

func (c Codec) String() string {
	switch c {
	case Opus:
		return "opus"
	case H264:
		return "h264"
	case ZoomShare:
		return "zoomshare"
	}
	return fmt.Sprintf("codec(%d)", int(c))
}

// Source identifies one stream: a participant's audio, camera or share.
type Source struct {
	Kind Kind
	SSRC uint32
	// UserID of the participant (Zoom's SSRCs are the user ID plus a stream index).
	UserID int
}

func (s Source) String() string { return fmt.Sprintf("%v/%d/%#x", s.Kind, s.UserID, s.SSRC) }

// UserIDFromSSRC returns the participant of a Zoom SSRC.
func UserIDFromSSRC(ssrc uint32) int { return int(ssrc &^ 0x3ff) }

// Packet is one received frame, decrypted and reassembled, still encoded.
type Packet struct {
	Source
	Codec Codec
	Data  []byte
	// PTS on the session timeline.
	PTS time.Duration
	// RTPTimestamp as received (90 kHz video, 48 kHz audio).
	RTPTimestamp uint32
	// Arrival time of the packet that completed the frame.
	Arrival time.Time
	// Keyframe: the access unit has an IDR picture (video only).
	Keyframe bool
	// Dropped packets the jitter buffer gave up on before this one (audio).
	Dropped int
	// Width and Height of the picture (encoded video from zoomer's encoders; 0 if unknown).
	Width, Height int
	// Session: screen share's session as Zoom numbers it (it goes up each
	// time a share starts, also when the sharer stops and restarts); 0 for
	// camera video and audio. See PerSession.
	Session int
}

// VideoFrame is a decoded picture in I420 (planar 4:2:0, 8 bit; chroma
// planes are (Width+1)/2 x (Height+1)/2).
type VideoFrame struct {
	Source
	// Session of the packet it was decoded from (screen share).
	Session       int
	PTS           time.Duration
	Width, Height int
	Y, U, V       []byte
	// FullRange: JPEG (0-255) rather than video (16-235) levels.
	FullRange bool
}

// AudioFrame is decoded audio: interleaved 16-bit PCM.
type AudioFrame struct {
	Source
	PTS        time.Duration
	SampleRate int
	Channels   int
	PCM        []int16
}

// Samples is the length of f per channel.
func (f *AudioFrame) Samples() int {
	if f.Channels <= 0 {
		return 0
	}
	return len(f.PCM) / f.Channels
}

// Duration of f.
func (f *AudioFrame) Duration() time.Duration {
	if f.SampleRate <= 0 {
		return 0
	}
	return time.Duration(f.Samples()) * time.Second / time.Duration(f.SampleRate)
}

// PacketSink consumes encoded packets.
type PacketSink interface {
	WritePacket(*Packet) error
	Close() error
}

// VideoSink consumes decoded pictures.
type VideoSink interface {
	WriteVideo(*VideoFrame) error
	Close() error
}

// AudioSink consumes decoded audio.
type AudioSink interface {
	WriteAudio(*AudioFrame) error
	Close() error
}
