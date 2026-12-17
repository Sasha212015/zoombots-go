package ffmpeg

import (
	"errors"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// H264Options configures NewH264Encoder.
type H264Options struct {
	// FPS the frames come at (default 15), Bitrate in bit/s (default 800 kbit/s).
	FPS, Bitrate int
	// KeyframeInterval (default 2 s): newcomers see the video after at most this.
	KeyframeInterval time.Duration
}

// H264Encoder encodes pictures (a media.VideoSink) as plain H.264
// (baseline profile, OpenH264 or libx264) into packets for out (e.g. a zoom.VideoSender): one Annex B
// access unit each, SPS/PPS in front of keyframes. A change of picture size
// starts a new encoder (and with it a keyframe).
type H264Encoder struct {
	out  media.PacketSink
	opts H264Options

	mu       sync.Mutex
	e        *avVenc
	w, h     int
	wantKey  bool
	closed   bool
	frameDur time.Duration
	pts      map[int64]time.Duration // 90 kHz -> the frame's own PTS
}

// NewH264Encoder returns an encoder writing to out.
func NewH264Encoder(out media.PacketSink, opts H264Options) *H264Encoder {
	if opts.FPS <= 0 {
		opts.FPS = 15
	}
	if opts.Bitrate <= 0 {
		opts.Bitrate = 800000
	}
	if opts.KeyframeInterval <= 0 {
		opts.KeyframeInterval = 2 * time.Second
	}
	return &H264Encoder{out: out, opts: opts}
}

// RequestKeyframe makes the next picture an IDR (a receiver lost the
// reference, see zoom.VideoSender).
func (enc *H264Encoder) RequestKeyframe() {
	enc.mu.Lock()
	enc.wantKey = true
	enc.mu.Unlock()
}

// WriteVideo encodes f at f.PTS.
func (enc *H264Encoder) WriteVideo(f *media.VideoFrame) error {
	enc.mu.Lock()
	defer enc.mu.Unlock()
	if enc.closed {
		return media.ErrClosed
	}
	cw := (f.Width + 1) / 2
	if len(f.Y) < f.Width*f.Height || len(f.U) < cw*((f.Height+1)/2) || len(f.V) < len(f.U) {
		return errors.New("ffmpeg: H264Encoder: picture planes too small")
	}
	if enc.e == nil || f.Width != enc.w || f.Height != enc.h {
		if err := enc.flush(); err != nil {
			return err
		}
		if enc.e != nil {
			enc.e.close()
			enc.e = nil
		}
		gop := int(enc.opts.KeyframeInterval * time.Duration(enc.opts.FPS) / time.Second)
		var err error
		if enc.e, err = openVenc(f.Width, f.Height, enc.opts.FPS, enc.opts.Bitrate, gop); err != nil {
			return avErr("open H.264 encoder", err)
		}
		enc.w, enc.h = f.Width, f.Height
	}
	force := enc.wantKey
	enc.wantKey = false
	if enc.pts == nil {
		enc.pts = map[int64]time.Duration{}
	}
	t90 := to90k(f.PTS)
	enc.pts[t90] = f.PTS
	if err := enc.e.send(f, t90, force); err != nil {
		return avErr("encode", err)
	}
	return enc.drain(f.Source)
}

func (enc *H264Encoder) drain(src media.Source) error {
	for {
		au, pts, key, err := enc.e.receive()
		if err != nil {
			return avErr("encode", err)
		}
		if au == nil {
			return nil
		}
		d, ok := enc.pts[pts]
		if ok {
			delete(enc.pts, pts)
		} else {
			d = from90k(pts)
		}
		if err := enc.out.WritePacket(&media.Packet{Source: media.Source{Kind: media.Video, SSRC: src.SSRC, UserID: src.UserID}, Codec: media.H264, Data: au, PTS: d, Keyframe: key, Width: enc.w, Height: enc.h}); err != nil {
			return err
		}
	}
}

func to90k(d time.Duration) int64   { return (int64(d)*9 + 50000) / 100000 }
func from90k(t int64) time.Duration { return time.Duration(t) * 100000 / 9 }

func (enc *H264Encoder) flush() error {
	if enc.e == nil {
		return nil
	}
	if err := enc.e.send(nil, 0, false); err != nil {
		return nil
	}
	return enc.drain(media.Source{})
}

// Close flushes the encoder and closes out.
func (enc *H264Encoder) Close() error {
	enc.mu.Lock()
	defer enc.mu.Unlock()
	if enc.closed {
		return nil
	}
	enc.closed = true
	err := enc.flush()
	if enc.e != nil {
		enc.e.close()
		enc.e = nil
	}
	if cerr := enc.out.Close(); err == nil {
		err = cerr
	}
	return err
}
