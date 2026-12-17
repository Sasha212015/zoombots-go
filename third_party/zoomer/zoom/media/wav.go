package media

import (
	"encoding/binary"
	"errors"
	"os"
	"sync"
	"time"
)

// WAV writes audio to a 16-bit PCM WAV file on its timeline: gaps between
// frames (silence suppression, a muted speaker) become silence. The first
// frame sets the format. The header is kept current, so the file stays
// valid if the process stops without closing it.
type WAV struct {
	mu       sync.Mutex
	f        *os.File
	rate, ch int
	samples  int64 // per channel
	start    time.Duration
	started  bool
	c        closer
	closed   bool
	// MaxGap: a longer gap is not filled (default 10 minutes).
	MaxGap time.Duration
}

// NewWAV creates path.
func NewWAV(path string) (*WAV, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &WAV{f: f, MaxGap: 10 * time.Minute}, nil
}

// WriteAudio appends f at its PTS.
func (w *WAV) WriteAudio(f *AudioFrame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrClosed
	}
	if f.Samples() == 0 {
		return nil
	}
	if !w.started {
		w.started, w.rate, w.ch, w.start = true, f.SampleRate, f.Channels, f.PTS
		if err := w.header(); err != nil {
			return err
		}
	}
	if f.SampleRate != w.rate || f.Channels != w.ch {
		return errors.New("media: WAV: audio format changed")
	}
	at := int64(f.PTS-w.start) * int64(w.rate) / int64(time.Second)
	pcm := f.PCM
	if gap := at - w.samples; gap > 0 && time.Duration(gap)*time.Second/time.Duration(w.rate) <= w.MaxGap {
		if err := w.write(make([]int16, int(gap)*w.ch)); err != nil {
			return err
		}
	} else if gap < 0 && -gap < int64(f.Samples()) {
		pcm = pcm[int(-gap)*w.ch:] // overlaps what is written: keep the new part
	} else if gap < 0 {
		return nil
	}
	return w.write(pcm)
}

func (w *WAV) write(pcm []int16) error {
	if _, err := w.f.Seek(0, 2); err != nil {
		return err
	}
	if err := binary.Write(w.f, binary.LittleEndian, pcm); err != nil {
		return err
	}
	w.samples += int64(len(pcm) / w.ch)
	return w.sizes()
}

func (w *WAV) header() error {
	h := make([]byte, 44)
	copy(h[0:], "RIFF")
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], uint16(w.ch))
	binary.LittleEndian.PutUint32(h[24:], uint32(w.rate))
	binary.LittleEndian.PutUint32(h[28:], uint32(w.rate*w.ch*2))
	binary.LittleEndian.PutUint16(h[32:], uint16(w.ch*2))
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	if _, err := w.f.WriteAt(h, 0); err != nil {
		return err
	}
	return w.sizes()
}

func (w *WAV) sizes() error {
	data := uint32(w.samples) * uint32(w.ch) * 2
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], 36+data)
	if _, err := w.f.WriteAt(b[:], 4); err != nil {
		return err
	}
	binary.LittleEndian.PutUint32(b[:], data)
	_, err := w.f.WriteAt(b[:], 40)
	return err
}

// Duration written so far.
func (w *WAV) Duration() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rate == 0 {
		return 0
	}
	return time.Duration(w.samples) * time.Second / time.Duration(w.rate)
}

// Close closes the file.
func (w *WAV) Close() error {
	return w.c.close(func() error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.closed = true
		return w.f.Close()
	})
}

// ReadWAV reads a 16-bit PCM WAV file into one frame.
func ReadWAV(path string) (*AudioFrame, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, errors.New("media: not a WAV file")
	}
	f := &AudioFrame{}
	for p := 12; p+8 <= len(b); {
		id, n := string(b[p:p+4]), int(binary.LittleEndian.Uint32(b[p+4:p+8]))
		body := b[p+8:]
		if n > len(body) {
			n = len(body)
		}
		switch id {
		case "fmt ":
			if n < 16 || binary.LittleEndian.Uint16(body[0:2]) != 1 || binary.LittleEndian.Uint16(body[14:16]) != 16 {
				return nil, errors.New("media: WAV must be 16-bit PCM")
			}
			f.Channels = int(binary.LittleEndian.Uint16(body[2:4]))
			f.SampleRate = int(binary.LittleEndian.Uint32(body[4:8]))
		case "data":
			f.PCM = make([]int16, n/2)
			for i := range f.PCM {
				f.PCM[i] = int16(binary.LittleEndian.Uint16(body[2*i:]))
			}
		}
		p += 8 + n + n%2
	}
	if f.Channels == 0 || f.PCM == nil {
		return nil, errors.New("media: WAV without fmt or data")
	}
	return f, nil
}

// Resample returns f at rate (linear interpolation; fine for speech).
func (f *AudioFrame) Resample(rate int) *AudioFrame {
	if f.SampleRate == rate || f.SampleRate <= 0 {
		return f
	}
	n, ch := f.Samples(), f.Channels
	m := int(int64(n) * int64(rate) / int64(f.SampleRate))
	out := &AudioFrame{Source: f.Source, PTS: f.PTS, SampleRate: rate, Channels: ch, PCM: make([]int16, m*ch)}
	for i := 0; i < m; i++ {
		x := float64(i) * float64(f.SampleRate) / float64(rate)
		j := int(x)
		frac := x - float64(j)
		for c := 0; c < ch; c++ {
			a := float64(f.PCM[j*ch+c])
			b := a
			if j+1 < n {
				b = float64(f.PCM[(j+1)*ch+c])
			}
			out.PCM[i*ch+c] = int16(a + (b-a)*frac)
		}
	}
	return out
}
