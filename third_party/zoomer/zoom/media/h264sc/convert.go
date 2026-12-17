// Package h264sc converts Zoom's screen-share video into standard H.264,
// in pure Go and without decoding it.
//
// Zoom's share encoder writes H.264 (CABAC) with one extension: a flag in
// front of every intra mb_type, and "screen-content" macroblocks, a
// lossless palette/run coding of text and UI (see tools/ffmpeg-zoom). To
// the rest of the stream such a macroblock is an I_PCM macroblock. The
// Converter re-encodes each slice's entropy coding: every macroblock keeps
// its syntax values (types, motion vectors, coefficients), screen-content
// ones become I_PCM with their pixels. Nothing is predicted, transformed or
// reconstructed, and the result decodes to the same pictures, bit for bit,
// in any H.264 decoder.
//
// The price is size: I_PCM stores 384 bytes per macroblock, where Zoom's
// coding of flat or text areas is far smaller, so keyframes of busy text
// grow a lot.
package h264sc

import (
	"errors"
	"fmt"
)

// Converter converts one share stream; it keeps its parameter sets
// between access units. Not safe for concurrent use.
type Converter struct {
	sps   map[int]*sps
	pps   map[int]*pps
	sc    scState
	dec   walker
	enc   walker
	info  [2][]mbInfo
	scPix [][384]byte
	slice int32
	// Plain: the input has no screen-content syntax (ordinary H.264, as
	// zoomer itself sends); slices are still re-encoded, as a check.
	Plain bool
}

// NewConverter returns a converter for a stream of Zoom's share encoder.
func NewConverter() *Converter {
	return &Converter{sps: map[int]*sps{}, pps: map[int]*pps{}}
}

// Convert converts one Annex B access unit; the result is Annex B with
// 4-byte start codes. Units other than CABAC slices are copied.
func (c *Converter) Convert(au []byte) ([]byte, error) {
	out := make([]byte, 0, len(au)+len(au)/2)
	for _, nal := range splitAnnexB(au) {
		if len(nal) == 0 {
			continue
		}
		conv, err := c.convertNAL(nal)
		if err != nil {
			return nil, err
		}
		out = append(out, 0, 0, 0, 1)
		out = append(out, conv...)
	}
	return out, nil
}

func (c *Converter) convertNAL(nal []byte) ([]byte, error) {
	typ := int(nal[0] & 31)
	switch typ {
	case 7:
		s, err := parseSPS(unescape(nal))
		if err != nil {
			return nil, err
		}
		if s.chromaFormatIdc != 1 || s.bitDepthLuma != 8 || s.bitDepthChroma != 8 {
			return nil, errors.New("h264sc: only 8-bit 4:2:0 is supported")
		}
		c.sps[s.id] = s
	case 8:
		p, err := parsePPS(unescape(nal), c.sps)
		if err != nil {
			return nil, err
		}
		c.pps[p.id] = p
	case 1, 5:
		return c.convertSlice(nal, typ)
	case 2, 3, 4:
		return nil, errors.New("h264sc: data partitioning is not supported")
	}
	return nal, nil
}

func (c *Converter) convertSlice(nal []byte, typ int) ([]byte, error) {
	rbsp := unescape(nal)
	h, err := parseSliceHeader(rbsp, typ, int(nal[0]>>5&3), c.sps, c.pps)
	if err != nil {
		return nil, err
	}
	if !h.pps.cabac {
		return nal, nil // Zoom's syntax is CABAC only
	}
	total := h.sps.widthMbs * h.sps.heightMbs
	if h.firstMb >= total {
		return nil, fmt.Errorf("h264sc: first_mb_in_slice %d out of range", h.firstMb)
	}
	for i := range c.info {
		if len(c.info[i]) != total {
			c.info[i] = make([]mbInfo, total)
		}
	}
	if !c.Plain && len(c.scPix) != total {
		c.scPix = make([][384]byte, total)
	}
	c.slice++

	r := &bitReader{b: rbsp, pos: h.headerBits}
	for !r.aligned() {
		if r.bit() != 1 {
			return nil, errors.New("h264sc: bad cabac_alignment_one_bit")
		}
	}
	w := &bitWriter{}
	w.copyBits(rbsp, 0, h.headerBits)
	for !w.aligned() {
		w.bit(1)
	}

	initType := 0
	if h.sliceType != sliceI {
		initType = 1 + h.cabacInit
	}
	dc := &coder{}
	dc.d.r = r
	initContexts(&dc.st, initType, h.qp)
	dc.d.init()
	ec := &coder{enc: true}
	ec.e.w = w
	initContexts(&ec.st, initType, h.qp)
	ec.e.init()
	c.sc.initSlice()

	c.dec = walker{c: dc, sc: !c.Plain, scs: &c.sc, scPix: c.scPix, info: c.info[0], hdr: h, wMbs: h.sps.widthMbs, slice: c.slice, chroma: true}
	c.enc = walker{c: ec, info: c.info[1], hdr: h, wMbs: h.sps.widthMbs, slice: c.slice, chroma: true}

	var m mbSyn
	for addr := h.firstMb; ; addr++ {
		if addr >= total {
			return nil, errors.New("h264sc: slice runs past the picture")
		}
		m = mbSyn{}
		if err := c.dec.macroblock(addr, &m); err != nil {
			return nil, fmt.Errorf("%w (MB %d)", err, addr)
		}
		if r.err != nil {
			return nil, fmt.Errorf("%w (MB %d)", r.err, addr)
		}
		if dc.err != nil {
			return nil, fmt.Errorf("%w (MB %d)", dc.err, addr)
		}
		if m.sc {
			m.sc, m.intra, m.itype = false, true, 25
		}
		if err := c.enc.macroblock(addr, &m); err != nil {
			return nil, err
		}
		end := dc.d.terminate()
		ec.e.terminate(end)
		if end == 1 {
			break
		}
	}
	w.alignZero() // the flush wrote the rbsp_stop_one_bit
	return append([]byte{nal[0]}, escape(w.b[1:])...), nil
}
