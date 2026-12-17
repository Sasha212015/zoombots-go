package media

import (
	"sync"
	"time"
)

// Timeline puts the frames of all streams of a session on one clock. Each
// stream's RTP clock has its own random origin; a stream follows its RTP
// timestamps (jitter free), offset so that its frames line up with when they
// arrived: by the earliest arrival seen, since no frame arrives before it
// was sent. That way a late first frame (the cached keyframe Zoom sends when
// a viewer joins carries an older timestamp) doesn't shift the stream.
//
// A stream is re-anchored at the arrival time when its timestamps jump by
// more than MaxJump (Zoom restarts them when a share is restarted) or fall
// behind the arrival times by more than MaxDrift.
type Timeline struct {
	mu      sync.Mutex
	start   time.Time
	started bool
	clocks  map[uint32]*streamClock
}

const (
	MaxJump  = 10 * time.Second
	MaxDrift = 3 * time.Second
)

type streamClock struct {
	rate     int64
	last     uint32
	ticks    int64         // RTP ticks since the anchor
	offset   time.Duration // PTS of tick 0: min(arrival - RTP time)
	lastPTS  time.Duration
	anchored bool
}

// NewTimeline returns an empty timeline; its zero is the first frame's arrival.
func NewTimeline() *Timeline { return &Timeline{clocks: map[uint32]*streamClock{}} }

// PTS returns the presentation time of a frame of the stream ssrc with RTP
// timestamp ts (clockRate Hz) that arrived at arrival. PTS never decreases
// within a stream.
func (t *Timeline) PTS(ssrc uint32, ts uint32, clockRate int, arrival time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		t.start, t.started = arrival, true
	}
	rel := arrival.Sub(t.start)
	c := t.clocks[ssrc]
	if c == nil {
		c = &streamClock{rate: int64(clockRate)}
		t.clocks[ssrc] = c
	}
	rtpTime := func() time.Duration { return time.Duration(c.ticks) * time.Second / time.Duration(c.rate) }
	anchor := !c.anchored
	if c.anchored {
		d := int64(int32(ts - c.last))
		if jump := time.Duration(d) * time.Second / time.Duration(c.rate); jump > MaxJump || jump < -MaxJump {
			anchor = true
		} else {
			c.ticks += d
			if o := rel - rtpTime(); o < c.offset {
				c.offset = o // arrived earlier than the stream so far implied
			} else if o > c.offset+MaxDrift {
				anchor = true // RTP time fell behind: a pause it doesn't show
			}
		}
	}
	if anchor {
		c.anchored, c.ticks, c.offset = true, 0, rel
		if c.offset < c.lastPTS {
			c.offset = c.lastPTS
		}
	}
	c.last = ts
	pts := c.offset + rtpTime()
	if pts < c.lastPTS {
		pts = c.lastPTS
	}
	c.lastPTS = pts
	return pts
}
