package media

import (
	"errors"
	"sync"
)

// ErrClosed is returned when writing to a closed sink.
var ErrClosed = errors.New("media: sink closed")

// closer runs a close function once; later calls return its first result.
type closer struct {
	once sync.Once
	err  error
}

func (c *closer) close(f func() error) error {
	c.once.Do(func() { c.err = f() })
	return c.err
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// Tee writes every packet to all sinks (all are written even if one fails;
// the first error is returned). Close closes them all.
func Tee(sinks ...PacketSink) PacketSink { return &tee{sinks: sinks} }

type tee struct {
	mu    sync.Mutex
	sinks []PacketSink
	c     closer
}

func (t *tee) WritePacket(p *Packet) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	var errs []error
	for _, s := range t.sinks {
		errs = append(errs, s.WritePacket(p))
	}
	return firstErr(errs...)
}

func (t *tee) Close() error {
	return t.c.close(func() error {
		t.mu.Lock()
		defer t.mu.Unlock()
		var errs []error
		for _, s := range t.sinks {
			errs = append(errs, s.Close())
		}
		return firstErr(errs...)
	})
}

// VideoTee writes every picture to all sinks.
func VideoTee(sinks ...VideoSink) VideoSink { return &videoTee{sinks: sinks} }

type videoTee struct {
	mu    sync.Mutex
	sinks []VideoSink
	c     closer
}

func (t *videoTee) WriteVideo(f *VideoFrame) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	var errs []error
	for _, s := range t.sinks {
		errs = append(errs, s.WriteVideo(f))
	}
	return firstErr(errs...)
}

func (t *videoTee) Close() error {
	return t.c.close(func() error {
		var errs []error
		for _, s := range t.sinks {
			errs = append(errs, s.Close())
		}
		return firstErr(errs...)
	})
}

// AudioTee writes all audio to all sinks.
func AudioTee(sinks ...AudioSink) AudioSink { return &audioTee{sinks: sinks} }

type audioTee struct {
	mu    sync.Mutex
	sinks []AudioSink
	c     closer
}

func (t *audioTee) WriteAudio(f *AudioFrame) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	var errs []error
	for _, s := range t.sinks {
		errs = append(errs, s.WriteAudio(f))
	}
	return firstErr(errs...)
}

func (t *audioTee) Close() error {
	return t.c.close(func() error {
		var errs []error
		for _, s := range t.sinks {
			errs = append(errs, s.Close())
		}
		return firstErr(errs...)
	})
}

// Route sends packets to sinks by key: open is called for the first packet
// of each new key and returns its sink. open may return a sink it returned
// before, so several keys share it (e.g. merging a participant's streams).
//
// When a stream (Source) moves on to a new key, its previous key is retired,
// and a sink is closed as soon as no key uses it any more; the rest are
// closed by Close. The new key's sink is opened before the old one is
// closed. A nil sink drops the key's packets; an error from open is
// returned for that packet and the key dropped too.
func Route(key func(*Packet) interface{}, open func(*Packet) (PacketSink, error)) PacketSink {
	return &router{key: key, open: open, sinks: map[interface{}]PacketSink{}, refs: map[PacketSink]int{}, current: map[Source]interface{}{}}
}

// PerSource routes each stream (Source) to its own sink, created on the
// stream's first packet.
func PerSource(newSink func(Source) (PacketSink, error)) PacketSink {
	return Route(func(p *Packet) interface{} { return p.Source }, func(p *Packet) (PacketSink, error) { return newSink(p.Source) })
}

// PerUser routes each participant to its own sink, created on their first
// packet: share it between a participant's audio and video streams to get
// both into one file.
func PerUser(newSink func(userID int) (PacketSink, error)) PacketSink {
	return Route(func(p *Packet) interface{} { return p.UserID }, func(p *Packet) (PacketSink, error) { return newSink(p.UserID) })
}

// PerSession routes each screen-share session (Packet.Session) to its own
// sink: when the sharer stops and starts again, the previous session's sink
// is closed and a new one opened. Camera video and audio (session 0) get one
// sink per stream.
func PerSession(newSink func(src Source, session int) (PacketSink, error)) PacketSink {
	type key struct {
		src     Source
		session int
	}
	return Route(func(p *Packet) interface{} { return key{p.Source, p.Session} }, func(p *Packet) (PacketSink, error) { return newSink(p.Source, p.Session) })
}

type router struct {
	mu      sync.Mutex
	key     func(*Packet) interface{}
	open    func(*Packet) (PacketSink, error)
	sinks   map[interface{}]PacketSink // key -> sink (nil: dropped)
	refs    map[PacketSink]int         // keys using a sink
	order   []PacketSink               // open sinks, in order of creation
	current map[Source]interface{}     // each stream's key
	c       closer
	closed  bool
}

func (r *router) WritePacket(p *Packet) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrClosed
	}
	k := r.key(p)
	s, ok := r.sinks[k]
	var openErr error
	if !ok {
		s, openErr = r.open(p)
		r.sinks[k] = s
		if s != nil {
			if r.refs[s] == 0 {
				r.order = append(r.order, s)
			}
			r.refs[s]++
		}
	}
	var closeErr error
	if old, had := r.current[p.Source]; !had || old != k {
		r.current[p.Source] = k
		if had {
			closeErr = r.retire(old)
		}
	}
	if openErr != nil {
		return openErr
	}
	if s == nil {
		return closeErr
	}
	return firstErr(s.WritePacket(p), closeErr)
}

// retire drops a key no stream uses any more, closing its sink if unused.
func (r *router) retire(k interface{}) error {
	for _, other := range r.current {
		if other == k {
			return nil
		}
	}
	s := r.sinks[k]
	delete(r.sinks, k)
	if s == nil {
		return nil
	}
	if r.refs[s]--; r.refs[s] > 0 {
		return nil
	}
	delete(r.refs, s)
	for i, o := range r.order {
		if o == s {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	return s.Close()
}

func (r *router) Close() error {
	return r.c.close(func() error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.closed = true
		var errs []error
		for _, s := range r.order {
			errs = append(errs, s.Close())
		}
		return firstErr(errs...)
	})
}

// AudioSwitch is an AudioSink that forwards to a target set (and changed)
// at run time, e.g. to have the meeting audio follow the current
// screen-share session's file. Without a target audio is dropped. It
// doesn't close its targets; Close only stops it.
type AudioSwitch struct {
	mu     sync.Mutex
	target AudioSink
	closed bool
}

// NewAudioSwitch returns a switch without a target.
func NewAudioSwitch() *AudioSwitch { return &AudioSwitch{} }

// Set makes target receive the audio from now on (nil: drop it).
func (s *AudioSwitch) Set(target AudioSink) {
	s.mu.Lock()
	s.target = target
	s.mu.Unlock()
}

// WriteAudio forwards f to the current target.
func (s *AudioSwitch) WriteAudio(f *AudioFrame) error {
	s.mu.Lock()
	t, closed := s.target, s.closed
	s.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if t == nil {
		return nil
	}
	if err := t.WriteAudio(f); err != ErrClosed {
		return err
	}
	return nil // the target was closed under us: its session ended
}

// Close stops the switch.
func (s *AudioSwitch) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// Kinds passes only packets of the given kinds to sink.
func Kinds(sink PacketSink, kinds ...Kind) PacketSink {
	return PacketFilter(sink, func(p *Packet) bool {
		for _, k := range kinds {
			if p.Kind == k {
				return true
			}
		}
		return false
	})
}

// PacketFilter passes only the packets keep accepts to sink.
func PacketFilter(sink PacketSink, keep func(*Packet) bool) PacketSink {
	return &filter{sink: sink, keep: keep}
}

type filter struct {
	sink PacketSink
	keep func(*Packet) bool
}

func (f *filter) WritePacket(p *Packet) error {
	if !f.keep(p) {
		return nil
	}
	return f.sink.WritePacket(p)
}

func (f *filter) Close() error { return f.sink.Close() }

// PacketFunc makes f a PacketSink (Close does nothing).
type PacketFunc func(*Packet) error

func (f PacketFunc) WritePacket(p *Packet) error { return f(p) }
func (f PacketFunc) Close() error                { return nil }

// VideoFunc makes f a VideoSink (Close does nothing).
type VideoFunc func(*VideoFrame) error

func (f VideoFunc) WriteVideo(v *VideoFrame) error { return f(v) }
func (f VideoFunc) Close() error                   { return nil }

// AudioFunc makes f an AudioSink (Close does nothing).
type AudioFunc func(*AudioFrame) error

func (f AudioFunc) WriteAudio(a *AudioFrame) error { return f(a) }
func (f AudioFunc) Close() error                   { return nil }
