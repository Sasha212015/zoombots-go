// Package raw writes streams as received, without decoding (pure Go).
package raw

import (
	"errors"
	"os"
	"sync"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v3/pkg/media/oggwriter"
)

// H264File writes the access units of video packets back to back: an H.264
// elementary stream. Screen share (media.ZoomShare) plays after
// zoom/media/h264sc's conversion (put an h264sc.PacketConverter in front).
// Write one stream per file (wrap with media.PerSource otherwise).
type H264File struct {
	mu sync.Mutex
	f  *os.File
}

// NewH264File creates path.
func NewH264File(path string) (*H264File, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &H264File{f: f}, nil
}

// WritePacket appends p's access unit; audio packets are ignored.
func (w *H264File) WritePacket(p *media.Packet) error {
	if p.Codec != media.H264 && p.Codec != media.ZoomShare {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return media.ErrClosed
	}
	_, err := w.f.Write(p.Data)
	return err
}

// Close closes the file.
func (w *H264File) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// OggOpus writes Opus packets into an Ogg Opus file (48 kHz mono), which
// players play without decoding by zoomer. One stream per file.
type OggOpus struct {
	mu sync.Mutex
	w  *oggwriter.OggWriter
}

// NewOggOpus creates path.
func NewOggOpus(path string) (*OggOpus, error) {
	w, err := oggwriter.New(path, 48000, 1)
	if err != nil {
		return nil, err
	}
	return &OggOpus{w: w}, nil
}

// WritePacket appends p; non-Opus packets are ignored.
func (o *OggOpus) WritePacket(p *media.Packet) error {
	if p.Codec != media.Opus {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.w == nil {
		return media.ErrClosed
	}
	if len(p.Data) == 0 {
		return errors.New("raw: empty Opus packet")
	}
	return o.w.WriteRTP(&rtp.Packet{Header: rtp.Header{Timestamp: p.RTPTimestamp}, Payload: p.Data})
}

// Close finishes the file.
func (o *OggOpus) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.w == nil {
		return nil
	}
	err := o.w.Close()
	o.w = nil
	return err
}
