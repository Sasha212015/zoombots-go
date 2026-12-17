package h264sc

import (
	"sync"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// PacketConverter is a media.PacketSink that turns screen-share packets
// (media.ZoomShare) into plain H.264 (media.H264) for next, so that any
// H.264 consumer (an MP4 muxer, a browser, a hardware decoder) can take
// Zoom's screen share. Other packets pass through unchanged.
//
// An access unit that doesn't convert (damaged by packet loss) is dropped
// and counted; the conversion of later ones doesn't depend on it.
type PacketConverter struct {
	next  media.PacketSink
	mu    sync.Mutex
	convs map[uint32]*Converter
	// Failed counts the dropped access units.
	Failed int
}

// NewPacketConverter returns a PacketConverter writing to next.
func NewPacketConverter(next media.PacketSink) *PacketConverter {
	return &PacketConverter{next: next, convs: map[uint32]*Converter{}}
}

func (p *PacketConverter) WritePacket(pkt *media.Packet) error {
	if pkt.Codec != media.ZoomShare {
		return p.next.WritePacket(pkt)
	}
	p.mu.Lock()
	c := p.convs[pkt.Source.SSRC]
	if c == nil {
		c = NewConverter()
		p.convs[pkt.Source.SSRC] = c
	}
	out, err := c.Convert(pkt.Data)
	if err != nil {
		p.Failed++
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	q := *pkt
	q.Codec, q.Data = media.H264, out
	return p.next.WritePacket(&q)
}

func (p *PacketConverter) Close() error { return p.next.Close() }
