// Package libopus decodes zoomer's audio packets with libopus, with packet
// loss concealment and in-band FEC for packets the jitter buffer dropped
// (zoom/media/ffmpeg decodes Opus too, without concealment).
//
// It uses cgo (gopkg.in/hraban/opus.v2), so it needs libopus and pkg-config
// installed, and the nolibopusfile build tag, which leaves out the wrapper's
// opusfile-based reader that zoomer doesn't use:
//
//	brew install opus pkgconf          # or: apt install libopus-dev pkg-config
//	go build -tags nolibopusfile ./...
package libopus

import (
	"fmt"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"gopkg.in/hraban/opus.v2"
)

const (
	// SampleRate is both Zoom's audio RTP clock and the decode rate.
	SampleRate = 48000
	// Channels decoded; Zoom sends mono and libopus downmixes otherwise.
	Channels = 1

	maxFrameSamples = SampleRate * 120 / 1000 // the longest Opus frame
)

// Decoder decodes the Opus packets of any number of audio streams into out.
// Frames lost in the network (reported by the jitter buffer in
// Packet.Dropped) are concealed; other gaps (Zoom's silence suppression) are
// left as gaps in the PTS, which media.WAV, media.Mixer and the MP4 writer
// fill with silence.
type Decoder struct {
	out media.AudioSink

	mu      sync.Mutex
	streams map[uint32]*stream
	closed  bool
	once    sync.Once
	err     error

	// Concealed: samples filled by concealment or FEC; BadPackets: packets
	// libopus could not decode (concealed instead).
	Concealed, BadPackets int
}

type stream struct {
	dec       *opus.Decoder
	src       media.Source
	pcm       []int16
	started   bool
	nextTs    uint32 // RTP timestamp right after the last decoded audio
	lastFrame int    // samples of the last decoded frame
}

// NewDecoder returns a decoder writing to out.
func NewDecoder(out media.AudioSink) *Decoder {
	return &Decoder{out: out, streams: map[uint32]*stream{}}
}

// WritePacket decodes an Opus packet (other packets are ignored).
func (d *Decoder) WritePacket(p *media.Packet) error {
	if p.Codec != media.Opus || len(p.Data) == 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return media.ErrClosed
	}
	s := d.streams[p.SSRC]
	if s == nil {
		dec, err := opus.NewDecoder(SampleRate, Channels)
		if err != nil {
			return err
		}
		s = &stream{dec: dec, src: p.Source, pcm: make([]int16, maxFrameSamples*Channels)}
		d.streams[p.SSRC] = s
	}
	if s.started && p.Dropped > 0 {
		if gap := int(int32(p.RTPTimestamp - s.nextTs)); gap > 0 && gap <= 10*SampleRate {
			if err := d.conceal(s, p, gap); err != nil {
				return err
			}
		}
	}
	n, decErr := s.dec.Decode(p.Data, s.pcm)
	if decErr != nil {
		// Keep the timeline: conceal one frame in place of the bad packet.
		d.BadPackets++
		if s.lastFrame == 0 {
			return nil
		}
		n = s.lastFrame
		if err := s.dec.DecodePLC(s.pcm[: n*Channels : n*Channels]); err != nil {
			return fmt.Errorf("libopus: decode failed (%v) and concealment failed: %w", decErr, err)
		}
		d.Concealed += n
	}
	s.lastFrame, s.started = n, true
	s.nextTs = p.RTPTimestamp + uint32(n)
	return d.emit(s, p.PTS, s.pcm[:n*Channels])
}

// conceal fills the frames the jitter buffer dropped before p (at most gap
// samples); the last one from p's in-band FEC when it has one.
func (d *Decoder) conceal(s *stream, p *media.Packet, gap int) error {
	frame := s.lastFrame
	if frame <= 0 || frame > maxFrameSamples {
		frame = SampleRate / 50
	}
	conceal := p.Dropped * frame
	if conceal > gap {
		conceal = gap
	}
	for done := 0; done < conceal; {
		n := frame
		if n > conceal-done {
			n = conceal - done
		}
		buf := s.pcm[: n*Channels : n*Channels]
		var err error
		last := done+n == conceal
		if last {
			err = s.dec.DecodeFEC(p.Data, buf)
		}
		if !last || err != nil {
			err = s.dec.DecodePLC(buf)
		}
		if err != nil {
			return fmt.Errorf("libopus: concealment failed: %w", err)
		}
		pts := p.PTS - time.Duration(conceal-done)*time.Second/SampleRate
		if err := d.emit(s, pts, buf); err != nil {
			return err
		}
		d.Concealed += n
		done += n
	}
	return nil
}

func (d *Decoder) emit(s *stream, pts time.Duration, pcm []int16) error {
	out := make([]int16, len(pcm))
	copy(out, pcm)
	return d.out.WriteAudio(&media.AudioFrame{Source: s.src, PTS: pts, SampleRate: SampleRate, Channels: Channels, PCM: out})
}

// Close closes out.
func (d *Decoder) Close() error {
	d.once.Do(func() {
		d.mu.Lock()
		d.closed = true
		d.mu.Unlock()
		d.err = d.out.Close()
	})
	return d.err
}
