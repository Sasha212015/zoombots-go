package ffmpeg

import (
	"errors"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// MP4Options configures NewMP4. The zero value writes video and audio.
type MP4Options struct {
	// NoVideo / NoAudio leave out that track.
	NoVideo, NoAudio bool
	// VideoBitrate in bit/s (default 2 Mbit/s), AudioBitrate (default 64 kbit/s per channel).
	VideoBitrate, AudioBitrate int
	// SampleRate and Channels of the audio track (default 48000 Hz, mono,
	// Zoom's Opus format). Audio of another rate is an error; channels are
	// converted.
	SampleRate, Channels int
	// Wait is how long (in media time) audio is held back waiting for the
	// first video frame, whose size the video track needs. If no video comes
	// by then, the file is written without video. Default 10 s.
	Wait time.Duration
	// MaxGap: gaps in the audio up to this long become silence; longer ones
	// are skipped (default 10 minutes).
	MaxGap time.Duration
}

// MP4 writes pictures (media.VideoSink) as H.264 and audio
// (media.AudioSink, e.g. a media.Mixer) as AAC into one MP4 file. It is
// fragmented, so the file stays playable if zoomer stops without Close.
//
// The video track takes the size of the first picture; later pictures of
// another size (a sharer switching windows) are scaled to it. Times are
// the frames' PTS, relative to the first frame written.
type MP4 struct {
	path string
	opts MP4Options

	mu       sync.Mutex
	w        *avMP4
	started  bool
	hasVideo bool
	videoOut bool // a picture has been encoded
	closed   bool
	t0       time.Duration
	pending  []*media.AudioFrame // audio before the first video frame

	frameSize int
	fifo      []int16 // interleaved audio not yet encoded
	pos       int64   // sample index of fifo[0]

	once sync.Once
	err  error
}

// NewMP4 returns a writer for path; the file is created on the first frame.
func NewMP4(path string, opts MP4Options) *MP4 {
	if opts.SampleRate == 0 {
		opts.SampleRate = 48000
	}
	if opts.Channels == 0 {
		opts.Channels = 1
	}
	if opts.Wait == 0 {
		opts.Wait = 10 * time.Second
	}
	if opts.MaxGap == 0 {
		opts.MaxGap = 10 * time.Minute
	}
	return &MP4{path: path, opts: opts}
}

func (m *MP4) start(first *media.VideoFrame) error {
	width, height, full := 0, 0, false
	if first != nil {
		width, height, full = first.Width, first.Height, first.FullRange
	}
	rate := m.opts.SampleRate
	if m.opts.NoAudio {
		rate = 0
	}
	var err error
	if m.w, err = openMP4(m.path, width, height, full, m.opts.VideoBitrate, rate, m.opts.Channels, m.opts.AudioBitrate); err != nil {
		return avErr("create "+m.path, err)
	}
	m.started, m.hasVideo = true, first != nil
	m.frameSize = m.w.audioFrameSize()
	m.t0 = -1
	if first != nil {
		m.t0 = first.PTS
	}
	for _, a := range m.pending {
		if m.t0 < 0 || a.PTS < m.t0 {
			m.t0 = a.PTS
		}
	}
	pending := m.pending
	m.pending = nil
	for _, a := range pending {
		if err := m.audio(a); err != nil {
			return err
		}
	}
	return nil
}

// WriteVideo encodes f.
func (m *MP4) WriteVideo(f *media.VideoFrame) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return media.ErrClosed
	}
	if m.opts.NoVideo {
		return nil
	}
	if !m.started {
		if err := m.start(f); err != nil {
			return err
		}
	}
	if !m.hasVideo {
		return nil // started without video (none came within Wait)
	}
	pts := f.PTS - m.t0
	if pts < 0 {
		return nil
	}
	cw := (f.Width + 1) / 2
	if len(f.Y) < f.Width*f.Height || len(f.U) < cw*((f.Height+1)/2) || len(f.V) < len(f.U) {
		return errors.New("ffmpeg: MP4: picture planes too small")
	}
	if !m.videoOut && pts > 0 {
		// Audio started first. The fragmented MP4 muxer would start the video
		// track at 0 regardless (no edit list), putting it out of sync, so
		// fill the lead-in with a black picture.
		if err := m.encodeVideo(black(f), 0); err != nil {
			return err
		}
	}
	return m.encodeVideo(f, pts)
}

func black(f *media.VideoFrame) *media.VideoFrame {
	cw, ch := (f.Width+1)/2, (f.Height+1)/2
	b := &media.VideoFrame{Width: f.Width, Height: f.Height, Y: make([]byte, f.Width*f.Height), U: make([]byte, cw*ch), V: make([]byte, cw*ch)}
	y, c := byte(16), byte(128)
	if f.FullRange {
		y = 0
	}
	for i := range b.Y {
		b.Y[i] = y
	}
	for i := range b.U {
		b.U[i], b.V[i] = c, c
	}
	return b
}

func (m *MP4) encodeVideo(f *media.VideoFrame, pts time.Duration) error {
	m.videoOut = true
	if err := m.w.video(f, to90k(pts)); err != nil {
		return avErr("encode video", err)
	}
	return nil
}

// WriteAudio encodes f at its PTS; gaps become silence.
func (m *MP4) WriteAudio(f *media.AudioFrame) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return media.ErrClosed
	}
	if m.opts.NoAudio || f.Samples() == 0 {
		return nil
	}
	if f.SampleRate != m.opts.SampleRate {
		return errors.New("ffmpeg: MP4: audio sample rate differs from MP4Options.SampleRate")
	}
	if !m.started {
		if !m.opts.NoVideo {
			m.pending = append(m.pending, f)
			if f.PTS-m.pending[0].PTS < m.opts.Wait {
				return nil
			}
		}
		return m.start(nil)
	}
	return m.audio(f)
}

func (m *MP4) audio(f *media.AudioFrame) error {
	if m.frameSize == 0 {
		return nil // no audio track
	}
	ch, rate := m.opts.Channels, int64(m.opts.SampleRate)
	at := int64(f.PTS-m.t0) * rate / int64(time.Second)
	n := f.Samples()
	expected := m.pos + int64(len(m.fifo)/ch)
	skip := 0
	if gap := at - expected; gap > 0 {
		if time.Duration(gap)*time.Second/time.Duration(rate) <= m.opts.MaxGap {
			m.fifo = append(m.fifo, make([]int16, int(gap)*ch)...)
		} else {
			// Too long to fill: finish what we have, continue at at.
			if err := m.encode(true); err != nil {
				return err
			}
			m.pos = at
		}
	} else if gap < 0 {
		skip = int(-gap) // overlaps audio already written: drop that part
		if skip >= n {
			return nil
		}
	}
	for i := skip; i < n; i++ {
		for c := 0; c < ch; c++ {
			var v int
			switch {
			case f.Channels == ch:
				v = int(f.PCM[i*ch+c])
			case ch == 1:
				for k := 0; k < f.Channels; k++ {
					v += int(f.PCM[i*f.Channels+k])
				}
				v /= f.Channels
			default:
				v = int(f.PCM[i*f.Channels+c%f.Channels])
			}
			m.fifo = append(m.fifo, int16(v))
		}
	}
	return m.encode(false)
}

// encode sends whole AAC frames from the FIFO (all of it, padded, if final).
func (m *MP4) encode(final bool) error {
	ch, fs := m.opts.Channels, m.frameSize
	if final && len(m.fifo)%(fs*ch) != 0 {
		m.fifo = append(m.fifo, make([]int16, fs*ch-len(m.fifo)%(fs*ch))...)
	}
	for len(m.fifo) >= fs*ch {
		if err := m.w.audio(m.fifo[:fs*ch], m.pos); err != nil {
			return avErr("encode audio", err)
		}
		m.fifo = m.fifo[fs*ch:]
		m.pos += int64(fs)
	}
	if len(m.fifo) == 0 {
		m.fifo = nil
	}
	return nil
}

// Close writes what is buffered and finishes the file.
func (m *MP4) Close() error {
	m.once.Do(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.closed = true
		if !m.started && len(m.pending) > 0 {
			if m.err = m.start(nil); m.err != nil {
				return
			}
		}
		if !m.started {
			return
		}
		if len(m.fifo) > 0 {
			m.err = m.encode(true)
		}
		if err := m.w.close(); err != nil && m.err == nil {
			m.err = avErr("close "+m.path, err)
		}
		m.w = nil
	})
	return m.err
}
