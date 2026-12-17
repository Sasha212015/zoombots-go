package h264sc

import "errors"

var errEOF = errors.New("h264sc: read past the end of the NAL unit")

// splitAnnexB returns the NAL units of an Annex B access unit, without
// start codes.
func splitAnnexB(b []byte) [][]byte {
	var nals [][]byte
	start := -1
	for i := 0; i+2 < len(b); {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if start >= 0 {
				nals = append(nals, trimZeros(b[start:i]))
			}
			i += 3
			start = i
			continue
		}
		i++
	}
	if start >= 0 && start < len(b) {
		nals = append(nals, b[start:])
	}
	return nals
}

// trimZeros drops trailing zero bytes (the leading zero of a 4-byte start
// code, or trailing_zero_8bits).
func trimZeros(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// unescape removes emulation prevention bytes: NAL unit -> RBSP.
func unescape(nal []byte) []byte {
	out := make([]byte, 0, len(nal))
	zeros := 0
	for _, c := range nal {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

// escape inserts emulation prevention bytes: RBSP -> NAL unit.
func escape(rbsp []byte) []byte {
	out := make([]byte, 0, len(rbsp)+len(rbsp)/64+4)
	zeros := 0
	for _, c := range rbsp {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

// bitReader reads an RBSP MSB first; past the end it returns zeros and sets err.
type bitReader struct {
	b   []byte
	pos int // in bits
	err error
}

func (r *bitReader) bit() uint32 {
	if r.pos >= 8*len(r.b) {
		r.err = errEOF
		r.pos++
		return 0
	}
	v := uint32(r.b[r.pos>>3]>>(7-uint(r.pos&7))) & 1
	r.pos++
	return v
}

func (r *bitReader) u(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		v = v<<1 | r.bit()
	}
	return v
}

func (r *bitReader) flag() bool { return r.bit() == 1 }

func (r *bitReader) ue() uint32 {
	lz := 0
	for r.bit() == 0 {
		lz++
		if lz > 31 || r.err != nil {
			if r.err == nil {
				r.err = errors.New("h264sc: invalid Exp-Golomb code")
			}
			return 0
		}
	}
	return (1<<uint(lz) - 1) + r.u(lz)
}

func (r *bitReader) se() int32 {
	k := r.ue()
	if k&1 == 1 {
		return int32((k + 1) / 2)
	}
	return -int32(k / 2)
}

func (r *bitReader) aligned() bool { return r.pos&7 == 0 }

// moreRBSPData: is there anything but the rbsp trailing bits left?
func (r *bitReader) moreRBSPData() bool {
	n := 8 * len(r.b)
	last := -1
	for i := n - 1; i >= r.pos; i-- {
		if r.b[i>>3]>>(7-uint(i&7))&1 == 1 {
			last = i
			break
		}
	}
	return last > r.pos
}

// bitWriter writes MSB first.
type bitWriter struct {
	b   []byte
	cur byte
	n   uint // bits in cur
}

func (w *bitWriter) bit(v uint32) {
	w.cur = w.cur<<1 | byte(v&1)
	w.n++
	if w.n == 8 {
		w.b = append(w.b, w.cur)
		w.cur, w.n = 0, 0
	}
}

func (w *bitWriter) bits(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bit(v >> uint(i))
	}
}

func (w *bitWriter) aligned() bool { return w.n == 0 }

// alignZero pads with zero bits to a byte boundary.
func (w *bitWriter) alignZero() {
	for w.n != 0 {
		w.bit(0)
	}
}

func (w *bitWriter) byte(v byte) {
	if w.n == 0 {
		w.b = append(w.b, v)
		return
	}
	w.bits(uint32(v), 8)
}

// copyBits copies bits [from, to) of r's buffer.
func (w *bitWriter) copyBits(b []byte, from, to int) {
	for i := from; i < to; i++ {
		w.bit(uint32(b[i>>3] >> (7 - uint(i&7))))
	}
}
