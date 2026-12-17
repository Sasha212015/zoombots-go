package libopus

import (
	"errors"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"gopkg.in/hraban/opus.v2"
)

// Encoder encodes audio (48 kHz; channels are mixed down to mono) into 20 ms
// Opus packets for out, e.g. a zoom.AudioSender. PTS of the packets follow
// the audio's.
type Encoder struct {
	out media.PacketSink
	enc *opus.Encoder

	mu      sync.Mutex
	buf     []int16
	pts     time.Duration // of buf[0]
	started bool
	closed  bool
	data    []byte
}

// FrameSamples is the length of each Opus packet (20 ms).
const FrameSamples = SampleRate / 50

// NewEncoder returns an encoder writing to out (Opus VoIP mode, 32 kbit/s).
func NewEncoder(out media.PacketSink) (*Encoder, error) {
	enc, err := opus.NewEncoder(SampleRate, Channels, opus.AppVoIP)
	if err != nil {
		return nil, err
	}
	if err := enc.SetBitrate(32000); err != nil {
		return nil, err
	}
	return &Encoder{out: out, enc: enc, data: make([]byte, 1500)}, nil
}

// WriteAudio encodes f, a whole packet at a time; a rest waits for more.
func (e *Encoder) WriteAudio(f *media.AudioFrame) error {
	if f.SampleRate != SampleRate {
		return errors.New("libopus: encoder needs 48 kHz audio")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return media.ErrClosed
	}
	if !e.started {
		e.started, e.pts = true, f.PTS
	}
	n := f.Samples()
	for i := 0; i < n; i++ {
		v := 0
		for c := 0; c < f.Channels; c++ {
			v += int(f.PCM[i*f.Channels+c])
		}
		e.buf = append(e.buf, int16(v/f.Channels))
	}
	for len(e.buf) >= FrameSamples {
		if err := e.encode(e.buf[:FrameSamples]); err != nil {
			return err
		}
		e.buf = e.buf[FrameSamples:]
	}
	return nil
}

func (e *Encoder) encode(pcm []int16) error {
	n, err := e.enc.Encode(pcm, e.data)
	if err != nil {
		return err
	}
	pkt := &media.Packet{Source: media.Source{Kind: media.Audio}, Codec: media.Opus, Data: append([]byte(nil), e.data[:n]...), PTS: e.pts}
	e.pts += 20 * time.Millisecond
	return e.out.WritePacket(pkt)
}

// Close encodes what is left (padded with silence) and closes out.
func (e *Encoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	var err error
	if len(e.buf) > 0 {
		err = e.encode(append(e.buf, make([]int16, FrameSamples-len(e.buf))...))
	}
	if cerr := e.out.Close(); err == nil {
		err = cerr
	}
	return err
}
