// Package ffmpeg decodes zoomer's streams and writes MP4 with the
// system's FFmpeg (9.x) through github.com/asticode/go-astiav: cgo, found
// with pkg-config (brew install ffmpeg pkgconf; apt install
// libavcodec-dev libavformat-dev libavdevice-dev libavfilter-dev
// libswscale-dev libswresample-dev pkg-config).
//
//   - NewDecoder: a media.PacketSink that decodes camera video (H.264),
//     screen share (Zoom's, converted to standard H.264 by
//     zoom/media/h264sc first) and audio (Opus) into a media.VideoSink and
//     a media.AudioSink.
//   - NewMP4: a media.VideoSink and media.AudioSink writing H.264 and AAC
//     into an MP4 file any player plays.
//   - NewH264Encoder: pictures to H.264 packets for sending.
//
// H.264 encoding uses libopenh264 if the FFmpeg has it, else libx264.
package ffmpeg

import (
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// Decoder decodes packets of any number of streams, each with its own
// codec instance, and writes pictures to Video and audio to Audio (either may
// be nil to skip that kind). Video streams start at their first keyframe.
type Decoder struct {
	video media.VideoSink
	audio media.AudioSink

	mu      sync.Mutex
	streams map[uint32]*stream
	closed  bool
	once    sync.Once
	err     error
}

type stream struct {
	d       *avDec
	src     media.Source
	session int
	codec   media.Codec
	keyed   bool
	failed  bool
}

// NewDecoder returns a decoder writing to video and audio.
func NewDecoder(video media.VideoSink, audio media.AudioSink) *Decoder {
	return &Decoder{video: video, audio: audio, streams: map[uint32]*stream{}}
}

// WritePacket decodes p and writes what it completes.
func (dec *Decoder) WritePacket(p *media.Packet) error {
	dec.mu.Lock()
	defer dec.mu.Unlock()
	if dec.closed {
		return media.ErrClosed
	}
	isAudio := p.Codec == media.Opus
	if (isAudio && dec.audio == nil) || (!isAudio && dec.video == nil) || len(p.Data) == 0 {
		return nil
	}
	s := dec.streams[p.SSRC]
	if s == nil {
		s = &stream{src: p.Source, codec: p.Codec}
		dec.streams[p.SSRC] = s
	}
	if s.failed {
		return nil
	}
	if s.d == nil {
		if !isAudio && !p.Keyframe {
			return nil // wait for a keyframe: nothing before it decodes
		}
		channels := 1
		if p.Codec == media.Opus && p.Data[0]&0x04 != 0 { // TOC stereo flag
			channels = 2
		}
		var err error
		if s.d, err = openDec(p.Codec, channels); err != nil {
			s.failed = true
			return avErr("open "+p.Codec.String()+" decoder", err)
		}
	}
	s.session = p.Session
	if err := s.d.send(p.Data, int64(p.PTS)); err != nil {
		// A damaged frame: report it, keep decoding the stream.
		return avErr("decode "+s.src.String(), err)
	}
	return dec.receive(s)
}

func (dec *Decoder) receive(s *stream) error {
	for {
		ok, err := s.d.receive()
		if err != nil {
			return avErr("decode "+s.src.String(), err)
		}
		if !ok {
			return nil
		}
		pts := time.Duration(s.d.frame.Pts())
		if s.codec == media.Opus {
			pcm, ch, rate, err := s.d.samples()
			if err != nil {
				return avErr("decode "+s.src.String(), err)
			}
			if err := dec.audio.WriteAudio(&media.AudioFrame{Source: s.src, PTS: pts, SampleRate: rate, Channels: ch, PCM: pcm}); err != nil {
				return err
			}
			continue
		}
		f, err := s.d.picture()
		if err != nil {
			return avErr("decode "+s.src.String(), err)
		}
		f.Source, f.PTS, f.Session = s.src, pts, s.session
		if err := dec.video.WriteVideo(f); err != nil {
			return err
		}
	}
}

// Close flushes every stream's decoder, frees them and closes Video and Audio.
func (dec *Decoder) Close() error {
	dec.once.Do(func() {
		dec.mu.Lock()
		defer dec.mu.Unlock()
		dec.closed = true
		var errs []error
		for _, s := range dec.streams {
			if s.d == nil {
				continue
			}
			if s.d.send(nil, 0) == nil {
				errs = append(errs, dec.receive(s))
			}
			s.d.close()
			s.d = nil
		}
		if dec.video != nil {
			errs = append(errs, dec.video.Close())
		}
		if dec.audio != nil && interface{}(dec.audio) != interface{}(dec.video) {
			errs = append(errs, dec.audio.Close())
		}
		for _, err := range errs {
			if err != nil {
				dec.err = err
				break
			}
		}
	})
	return dec.err
}
