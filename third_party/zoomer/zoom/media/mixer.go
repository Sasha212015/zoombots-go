package media

import (
	"sync"
	"time"
)

// Mixer mixes the audio of all sources (participants) into one stream on
// the session timeline, as Zoom's own client does with the per-speaker
// streams it receives. It writes to out with a delay of Latency, so that
// every speaker's audio for a stretch of time has arrived before it is mixed.
//
// Input must be at the mixer's sample rate (48 kHz, Zoom's Opus rate, by
// default); channels are converted to the mixer's (mono by default).
type Mixer struct {
	out        AudioSink
	SampleRate int
	Channels   int
	Latency    time.Duration

	mu      sync.Mutex
	buf     []int32 // interleaved, from sample base
	base    int64   // sample index of buf[0]
	started bool
	end     int64 // furthest sample written
	c       closer
	closed  bool
}

// NewMixer returns a mixer writing to out (48 kHz mono, 500 ms latency;
// change the fields before the first write).
func NewMixer(out AudioSink) *Mixer {
	return &Mixer{out: out, SampleRate: 48000, Channels: 1, Latency: 500 * time.Millisecond}
}

// WriteAudio adds f to the mix at f.PTS.
func (m *Mixer) WriteAudio(f *AudioFrame) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	n := f.Samples()
	if n == 0 {
		return nil
	}
	at := int64(f.PTS) * int64(m.SampleRate) / int64(time.Second)
	if !m.started {
		m.started, m.base, m.end = true, at, at
	}
	if at+int64(n) <= m.base {
		return nil // too late, already mixed
	}
	// A long silence (nobody talking: no packets at all): write what we
	// have and continue at at, rather than buffering the silence.
	if at > m.end+int64(m.SampleRate)*2 {
		if err := m.flush(m.end); err != nil {
			return err
		}
		m.base, m.end = at, at
	}
	ch := m.Channels
	for i := 0; i < n; i++ {
		pos := at + int64(i)
		if pos < m.base {
			continue
		}
		off := int(pos-m.base) * ch
		for len(m.buf) < off+ch {
			m.buf = append(m.buf, 0)
		}
		for c := 0; c < ch; c++ {
			m.buf[off+c] += int32(sampleFor(f, i, c, ch))
		}
	}
	if end := at + int64(n); end > m.end {
		m.end = end
	}
	return m.flush(m.end - int64(m.Latency)*int64(m.SampleRate)/int64(time.Second))
}

// sampleFor returns channel c (of outCh) of sample i of f, mixing or copying channels.
func sampleFor(f *AudioFrame, i, c, outCh int) int {
	in := f.Channels
	if in == outCh {
		return int(f.PCM[i*in+c])
	}
	if outCh == 1 { // downmix
		s := 0
		for k := 0; k < in; k++ {
			s += int(f.PCM[i*in+k])
		}
		return s / in
	}
	return int(f.PCM[i*in+c%in])
}

// flush writes the mix up to sample upTo.
func (m *Mixer) flush(upTo int64) error {
	if upTo <= m.base {
		return nil
	}
	n := int(upTo - m.base)
	ch := m.Channels
	if n*ch > len(m.buf) {
		for len(m.buf) < n*ch {
			m.buf = append(m.buf, 0)
		}
	}
	pcm := make([]int16, n*ch)
	for i, v := range m.buf[:n*ch] {
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		pcm[i] = int16(v)
	}
	out := &AudioFrame{Source: Source{Kind: Audio}, PTS: time.Duration(m.base) * time.Second / time.Duration(m.SampleRate), SampleRate: m.SampleRate, Channels: ch, PCM: pcm}
	m.buf = append(m.buf[:0], m.buf[n*ch:]...)
	m.base = upTo
	return m.out.WriteAudio(out)
}

// Close writes what is left and closes out.
func (m *Mixer) Close() error {
	return m.c.close(func() error {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.closed = true
		err := m.flush(m.end)
		return firstErr(err, m.out.Close())
	})
}
