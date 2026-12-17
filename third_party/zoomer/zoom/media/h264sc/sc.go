package h264sc

import (
	"errors"
	"math/bits"
)

// Zoom's screen-content ("SC") macroblock: a lossless per-plane
// palette/run coding, in the CABAC stream after a flag in front of every
// intra mb_type. Ported from tools/ffmpeg-zoom/h264-zoom-screen-content.patch
// (itself transcribed from Zoom's web SDK decoder); see its README for the
// bitstream.

var errSC = errors.New("h264sc: invalid screen-content macroblock")

var scFlagInit = [3]byte{0x44, 0x09, 0x59}

var scCtxInit = [38]byte{
	0x1d, 0x59, 0x71, 0x10, 0x59, 0x08, 0x31, 0x29, 0x61, 0x30, 0x39, 0x30, 0x40,
	0x20, 0x21, 0x08, 0x08, 0x20, 0x0e, 0x00, 0x0f, 0x0f, 0x0f, 0x0f, 0x11, 0x0f,
	0x0f, 0x09, 0x0f, 0x09, 0x08, 0x7c, 0x07, 0x39, 0x04, 0x04, 0x04, 0x04,
}

type scPlane struct {
	mode    int // 1/2 pixel coding mode, then palette size; 0 = all lines coded
	pal     [256]byte
	two     [2]byte
	ncolors uint8
	colors  [256]byte
	dir     uint8
	nlines  uint8
	first   uint8
	fa      uint8
	fb      uint8
	fc      uint8
	mask    uint16
}

// scState is what persists between SC macroblocks (FFmpeg keeps it in the
// slice context).
type scState struct {
	flag   [3]ctxState
	ctx    [38]ctxState
	planes [2][3]scPlane
	toggle int
	run    int
	remap  [256]byte
}

func (s *scState) initSlice() {
	for i, b := range scFlagInit {
		s.flag[i] = stateFromByte(b)
	}
	for i, b := range scCtxInit {
		s.ctx[i] = stateFromByte(b)
	}
}

const scWS = 24 // work buffer stride: a border column and row around the 16x16 plane

type scDec struct {
	d     *cabacDec
	s     *scState
	w     *scPlane
	n     *scPlane
	buf   []byte // work buffer, 18 x scWS
	o     int    // offset of the top-left pixel in buf
	size  int
	log2  uint
	left  bool
	top   bool
	list  []byte
	nlist int
	err   bool
}

func (z *scDec) dec(i int) int { return z.d.decision(&z.s.ctx[i]) }
func (z *scDec) byp() int      { return z.d.bypass() }

func (z *scDec) bitsN(n int) int {
	v := 0
	for ; n > 0; n-- {
		v = v<<1 | z.byp()
	}
	return v
}

// scBits: bits needed for the values 0..n (Zoom's table).
func scBits(n int) int {
	if n <= 0 {
		return 0
	}
	return bits.Len(uint(n))
}

// se: signed Exp-Golomb (k = 0) in bypass bins.
func (z *scDec) se() int {
	k, v, x := 0, 0, 0
	for k < 17 && z.byp() == 1 {
		v += 1 << uint(k)
		k++
	}
	for i := k; i > 0; i-- {
		x = x<<1 | z.byp()
	}
	x += v
	if x&1 == 1 {
		return x>>1 + 1
	}
	return -(x >> 1)
}

// color: a colour from the neighbour list or 8 raw bits (f11229).
func (z *scDec) color(at int) {
	if z.nlist > 0 && z.dec(16) == 1 {
		if z.nlist >= 2 {
			idx := z.bitsN(scBits(z.nlist - 1))
			if idx >= z.nlist {
				z.err = true
				return
			}
			z.buf[at] = z.list[idx]
		} else {
			z.buf[at] = z.list[0]
		}
		return
	}
	z.buf[at] = byte(z.bitsN(8))
}

func (z *scDec) newColor(at int) {
	z.color(at)
	if z.w.mode >= 256 {
		z.err = true
		return
	}
	z.s.remap[z.buf[at]] = byte(z.w.mode)
	z.w.pal[z.w.mode] = z.buf[at]
	z.w.mode++
}

// pixel1: one pixel, predicted by pred; mode >= 0: pred equals the pixel
// across, -1: first of a line, -2: run context (f11222).
func (z *scDec) pixel1(at int, pred byte, mode int) {
	c := z.s.run
	if mode >= 0 {
		c = 16
	} else if mode == -1 {
		c = 15
	}
	if z.dec(17+c) == 1 {
		z.buf[at] = pred
		z.s.run++
		return
	}
	z.s.run = 0
	pi := int(z.s.remap[pred])
	k := z.w.mode - b2i(pi != 255)
	if k != 0 {
		v := z.bitsN(scBits(k))
		v += b2i(v >= pi)
		if v < z.w.mode {
			z.buf[at] = z.w.pal[v]
			return
		}
	}
	z.newColor(at)
}

// pixel2: one pixel, predicted by the previous pixel l and the one across a (f11221).
func (z *scDec) pixel2(at int, l, a byte) {
	if z.dec(17+z.s.run) == 1 {
		z.buf[at] = l
		z.s.run++
		return
	}
	z.s.run = 0
	if z.dec(32) == 1 {
		z.buf[at] = a
		return
	}
	pl, pa := int(z.s.remap[l]), int(z.s.remap[a])
	k := z.w.mode - b2i(pl != 255) - b2i(pa != 255)
	if k < 0 {
		z.err = true
		return
	}
	if k != 0 {
		v := z.bitsN(scBits(k))
		lo, hi := pl, pa
		if lo > hi {
			lo, hi = hi, lo
		}
		v += b2i(v >= lo)
		v += b2i(v >= hi)
		if v < z.w.mode {
			z.buf[at] = z.w.pal[v]
			return
		}
	}
	z.newColor(at)
}

func (z *scDec) pixel(at int, l, a byte) {
	if l == a {
		z.pixel1(at, l, int(a))
	} else {
		z.pixel2(at, l, a)
	}
}

func (z *scDec) fill(p, step, v int) {
	for i := 0; i < z.size; i++ {
		z.buf[p+i*step] = byte(v)
	}
}

var scGradW = [16]int{0, 1, 2, 3, 4, 5, 6, 8, 9, 10, 11, 12, 13, 14, 15, 16}

func (z *scDec) gradient(p, step, v, delta int) {
	round := 1 << (z.log2 - 1)
	for i := 0; i < z.size; i++ {
		z.buf[p+i*step] = byte(v + ((scGradW[i]*delta + round) >> z.log2))
	}
}

// plane decodes one plane of a screen-content MB (f11233).
func (z *scDec) plane() error {
	I, N := z.w, z.n
	S, st := z.size, scWS
	full := 1<<uint(S) - 1
	d := z.o
	var dir, mask int

	if z.dec(b2i(N.dir == 0)&b2i(z.left)) == 1 {
		dir = 0
	} else if z.dec(2) == 1 {
		dir = 1
	} else {
		dir = 2
	}
	I.dir = uint8(dir)
	I.mask = 0
	I.nlines, I.first, I.fa, I.fb, I.fc = 0, 0, 0, 0, 0

	if dir < 2 {
		pred := 0
		if dir == 0 && z.left && N.dir == 0 {
			pred = int(N.mask)
		}
		ls, ps := st, 1 // from one line to the next, along a line
		if dir == 1 {
			ls, ps = 1, st
		}
		nsc := z.left
		if dir == 1 {
			nsc = z.top
		}
		var hist [256]uint8
		ncol := 0

		if z.dec(3+b2i(pred == full)) == 1 {
			mask = full
			I.first = 0
			I.nlines = uint8(S)
		} else {
			mask = 0
			for i := 0; i < S; i++ {
				mask |= z.dec(5+(pred>>uint(i))&1) << uint(i)
			}
			if mask == 0 {
				return errSC
			}
			I.first = uint8(bits.TrailingZeros(uint(mask)))
			I.nlines = uint8(bits.OnesCount(uint(mask)))
		}
		I.mask = uint16(mask)
		if I.nlines >= 2 {
			nfb, nfa, nfc := 0, 0, 0
			if z.left {
				nfb, nfa, nfc = int(N.fb), int(N.fa), int(N.fc)
			}
			I.fb = uint8(z.dec(7 + nfb))
			if I.fb != 0 {
				I.fa = uint8(z.dec(9 + nfa))
				if I.fa == 0 {
					I.fc = uint8(z.dec(11 + nfc))
				}
			}
		}

		bitsLeft := mask >> I.first
		p := d + int(I.first)*ls
		nl := int(I.nlines)
		q := p + ls - st - 1 // the neighbour pixel of line p
		switch {
		case I.fa != 0:
			if !nsc {
				v := z.bitsN(8)
				I.colors[0] = byte(v)
				for ; nl > 0; bitsLeft, p = bitsLeft>>1, p+ls {
					if bitsLeft&1 == 1 {
						z.fill(p, ps, v)
						nl--
					}
				}
				ncol = 1
			} else {
				for ; nl > 0; bitsLeft, p, q = bitsLeft>>1, p+ls, q+ls {
					if bitsLeft&1 == 1 {
						v := int(z.buf[q])
						z.fill(p, ps, v)
						if hist[v] == 0 {
							I.colors[ncol&255] = byte(v)
							ncol++
						}
						hist[v]++
						nl--
					}
				}
			}
		case I.fc != 0:
			var v int
			if !nsc {
				v = z.bitsN(8)
			} else {
				v = int(z.buf[q]) + z.se()
			}
			for ; nl > 0; bitsLeft, p = bitsLeft>>1, p+ls {
				if bitsLeft&1 == 1 {
					z.fill(p, ps, v)
					nl--
				}
			}
			I.colors[0] = byte(v)
			ncol = 1
		default:
			var tmp byte
			pp, pstep := q, ls
			if !nsc {
				pstep = 0
			}
			have := nsc
			for ; nl > 0; bitsLeft, p, pp = bitsLeft>>1, p+ls, pp+pstep {
				if bitsLeft&1 == 1 {
					var v int
					if have {
						prev := tmp
						if nsc && pstep != 0 {
							prev = z.buf[pp]
						}
						v = int(byte(int(prev) + z.se()))
					} else {
						v = z.bitsN(8)
					}
					tmp = byte(v)
					if I.fb != 0 {
						z.fill(p, ps, v)
					} else {
						z.gradient(p, ps, v, int(int16(z.se())))
					}
					if hist[v] == 0 {
						I.colors[ncol&255] = byte(v)
						ncol++
					}
					hist[v]++
					have = true
					nl--
				}
			}
		}
		I.ncolors = uint8(ncol)
		if z.err {
			return errSC
		}
	}
	mask = int(I.mask)
	I.mode = 0
	if mask == full {
		return nil
	}

	nm := 0
	if z.left && N.mode == 2 {
		nm = 1
	}
	I.mode = z.dec(13+nm) + 1
	switch {
	case !z.left:
		z.list = I.colors[:]
		z.nlist = 0
		if I.nlines != 0 {
			z.nlist = int(I.ncolors)
		}
	case N.mode == 0:
		z.list = N.colors[:]
		z.nlist = int(N.ncolors)
	default:
		z.list = N.pal[:]
		z.nlist = N.mode
	}

	if I.mode == 2 {
		ls := st
		if dir == 1 {
			ls = 1
		}
		ps := st + 1 - ls
		switch {
		case z.nlist == 2 && z.dec(15) == 1:
			I.two[0], I.two[1] = z.list[0], z.list[1]
		case z.nlist == 0:
			I.two[0] = byte(z.bitsN(8))
			I.two[1] = byte(z.bitsN(8))
		default:
			z.color(z.tmpAt(0))
			I.two[0] = z.buf[z.tmpAt(0)]
			z.color(z.tmpAt(1))
			I.two[1] = z.buf[z.tmpAt(1)]
		}
		I.pal[0], I.pal[1] = I.two[0], I.two[1]
		for i := 0; i < S; i++ {
			p := d + i*ls
			if (mask>>uint(i))&1 == 1 {
				continue
			}
			run := 0
			c := z.byp()
			z.buf[p] = I.two[c]
			for j := 1; j < S; j++ {
				at := p + j*ps
				ctx := run
				if i > 0 && z.buf[at-ls] == z.buf[at-ps] {
					ctx = 16
				}
				b := z.dec(17 + ctx)
				if b == 0 {
					c ^= 1
				}
				z.buf[at] = I.two[c]
				if b == 1 {
					run++
				} else {
					run = 0
				}
			}
			z.s.run = run
		}
		if z.err {
			return errSC
		}
		return nil
	}

	for i := range z.s.remap {
		z.s.remap[i] = 255
	}
	if dir == 2 {
		z.color(d)
		z.s.remap[z.buf[d]] = 0
		I.pal[0] = z.buf[d]
		I.mode = 1
		z.s.run = 0
		for j := 1; j < S; j++ {
			z.pixel1(d+j, z.buf[d+j-1], -2)
		}
		for r := 1; r < S; r++ {
			p := d + r*st
			z.pixel1(p, z.buf[p-st], -1)
			z.s.run = 0
			for j := 1; j < S; j++ {
				z.pixel(p+j, z.buf[p+j-1], z.buf[p+j-st])
			}
		}
	} else {
		ls := st
		if dir == 1 {
			ls = 1
		}
		ps := st + 1 - ls
		I.mode = 0
		for i := int(I.first) - 1; i >= 0; i-- {
			p := d + i*ls
			z.pixel1(p, z.buf[p+ls], -1)
			z.s.run = 0
			for j := 1; j < S; j++ {
				z.pixel(p+j*ps, z.buf[p+(j-1)*ps], z.buf[p+j*ps+ls])
			}
		}
		for i := int(I.first) + 1; i < S; i++ {
			p := d + i*ls
			if (mask>>uint(i))&1 == 1 {
				continue
			}
			z.pixel1(p, z.buf[p-ls], -1)
			z.s.run = 0
			for j := 1; j < S; j++ {
				z.pixel(p+j*ps, z.buf[p+(j-1)*ps], z.buf[p+j*ps-ls])
			}
		}
	}
	if z.err {
		return errSC
	}
	return nil
}

// tmpAt: scratch bytes past the plane in the work buffer, for colours that
// aren't pixels (I->two in the C).
func (z *scDec) tmpAt(i int) int { return 17*scWS + 20 + i }

// decodeSC decodes a screen-content MB into pcm (I_PCM layout: 256 luma,
// 64 Cb, 64 Cr). left/top are the neighbouring SC MBs' samples in the same
// slice, or nil.
func decodeSC(d *cabacDec, s *scState, left, top *[384]byte, pcm *[384]byte) error {
	var work [18 * scWS]byte
	cur := s.toggle
	s.toggle ^= 1
	z := scDec{d: d, s: s, buf: work[:], o: scWS + 1, left: left != nil, top: top != nil}
	for p := 0; p < 3; p++ {
		S, off := 16, 0
		if p > 0 {
			S, off = 8, 256+64*(p-1)
		}
		for i := range work {
			work[i] = 0
		}
		if left != nil {
			for i := 0; i < S; i++ {
				work[z.o+i*scWS-1] = left[off+i*S+S-1]
			}
		}
		if top != nil {
			copy(work[z.o-scWS:z.o-scWS+S], top[off+(S-1)*S:off+S*S])
		}
		z.size = S
		z.log2 = 4
		if p > 0 {
			z.log2 = 3
		}
		z.w = &s.planes[cur][p]
		z.n = &s.planes[cur^1][p]
		z.list, z.nlist, z.err = nil, 0, false
		if err := z.plane(); err != nil {
			return err
		}
		for i := 0; i < S; i++ {
			copy(pcm[off+i*S:off+i*S+S], work[z.o+i*scWS:z.o+i*scWS+S])
		}
	}
	return nil
}
