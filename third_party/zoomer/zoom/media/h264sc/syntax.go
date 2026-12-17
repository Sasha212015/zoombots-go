package h264sc

import "errors"

// The macroblock layer of a CABAC slice (7.3.5, 9.3), walked once to decode
// Zoom's slice into mbSyn and once to encode mbSyn as standard H.264. Only
// the syntax is handled: no prediction, transform or reconstruction.

type mbKind uint8

const (
	kindINxN mbKind = iota + 1
	kindI16
	kindPCM
	kindSC // Zoom's screen-content MB (input only): intra, not I_NxN, no coefficients
	kindInter
)

// mbInfo is what neighbouring macroblocks' contexts need.
type mbInfo struct {
	slice      int32 // slice number; availability is "same slice"
	kind       mbKind
	skip       bool
	direct16   bool // B_Skip or B_Direct_16x16
	t8x8       bool
	cbp        uint8
	chromaPred uint8
	cbfDC      [3]bool    // luma DC, Cb DC, Cr DC
	cbf        [16]bool   // luma 4x4, raster
	cbfC       [2][4]bool // chroma AC 4x4, raster
	ref        [2][4]int8 // per 8x8, raster
	mvd        [2][16][2]uint8
}

// mbSyn holds one macroblock's syntax element values.
type mbSyn struct {
	skip, intra, sc bool
	itype           int // 0 I_NxN, 1..24 I_16x16, 25 I_PCM
	ptype, btype    int
	sub             [4]int
	t8x8            bool
	predFlag        [16]bool
	rem             [16]int
	chromaPred      int
	ref             [2][4]int
	mvd             [2][16][2]int // per partition, at its top-left 4x4 (raster)
	cbp             int
	qpDelta         int
	lumaDC          [16]int32
	luma            [16][16]int32 // by luma4x4BlkIdx, in scan order
	luma8           [4][64]int32
	chromaDC        [2][4]int32
	chromaAC        [2][4][15]int32
	pcm             [384]byte
}

const (
	treeI = iota
	treeISuffix
	treeP
	treeB
	treeSubP
	treeSubB
)

type walker struct {
	c       *coder
	sc      bool // Zoom's screen-content syntax and semantics (the input)
	scs     *scState
	scPix   [][384]byte
	info    []mbInfo
	hdr     *sliceHeader
	wMbs    int
	slice   int32
	lastDQP int
	chroma  bool
}

var errSyntax = errors.New("h264sc: invalid slice data")

// maxValue bounds motion vector differences and coefficient levels, beyond
// anything 8-bit H.264 allows (|mvd| < 2^15 quarter samples, |level| <=
// 2^15), so they can't overflow.
const maxValue = 1 << 16

func blkXY(blk int) (int, int) {
	return blk&1 | (blk>>2&1)<<1, blk>>1&1 | (blk>>3)<<1
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// geometry of a partition, in 4x4 blocks
type part struct{ x, y, w, h int }

var (
	parts16x16 = []part{{0, 0, 4, 4}}
	parts16x8  = []part{{0, 0, 4, 2}, {0, 2, 4, 2}}
	parts8x16  = []part{{0, 0, 2, 4}, {2, 0, 2, 4}}
	parts8x8   = []part{{0, 0, 2, 2}, {2, 0, 2, 2}, {0, 2, 2, 2}, {2, 2, 2, 2}}
	sub8x8     = []part{{0, 0, 2, 2}}
	sub8x4     = []part{{0, 0, 2, 1}, {0, 1, 2, 1}}
	sub4x8     = []part{{0, 0, 1, 2}, {1, 0, 1, 2}}
	sub4x4     = []part{{0, 0, 1, 1}, {1, 0, 1, 1}, {0, 1, 1, 1}, {1, 1, 1, 1}}
)

// B sub_mb_type: prediction (1 L0, 2 L1, 3 Bi; 0 direct) and shape
var (
	bSubPred  = [13]int{0, 1, 2, 3, 1, 1, 2, 2, 3, 3, 1, 2, 3}
	bSubShape = [13][]part{nil, sub8x8, sub8x8, sub8x8, sub8x4, sub4x8, sub8x4, sub4x8, sub8x4, sub4x8, sub4x4, sub4x4, sub4x4}
	pSubShape = [4][]part{sub8x8, sub8x4, sub4x8, sub4x4}
	bPairPred = [9][2]int{{1, 1}, {2, 2}, {1, 2}, {2, 1}, {1, 3}, {2, 3}, {3, 1}, {3, 2}, {3, 3}}
)

func (w *walker) neighbours(addr int) (A, B *mbInfo) {
	x := addr % w.wMbs
	if x > 0 && w.info[addr-1].slice == w.slice {
		A = &w.info[addr-1]
	}
	if addr >= w.wMbs && w.info[addr-w.wMbs].slice == w.slice {
		B = &w.info[addr-w.wMbs]
	}
	return
}

// macroblock walks macroblock_layer (with mb_skip_flag before it).
func (w *walker) macroblock(addr int, m *mbSyn) error {
	c := w.c
	cur := &w.info[addr]
	*cur = mbInfo{slice: w.slice}
	A, B := w.neighbours(addr)
	st := w.hdr.sliceType

	if st != sliceI {
		base := 11
		if st == sliceB {
			base = 24
		}
		inc := b2i(A != nil && !A.skip) + b2i(B != nil && !B.skip)
		m.skip = c.bin(base+inc, b2i(m.skip)) == 1
		if m.skip {
			cur.skip, cur.kind, cur.direct16 = true, kindInter, st == sliceB
			w.lastDQP = 0
			return nil
		}
	}

	switch st {
	case sliceI:
		m.intra = true
	case sliceP:
		v := m.ptype
		if m.intra {
			v = 4
		}
		v = c.tree(treeP, v, func(bin func(int) int) int {
			if bin(14) == 1 {
				return 4
			}
			if bin(15) == 0 {
				return 3 * bin(16)
			}
			return 2 - bin(17)
		})
		m.intra = v == 4
		if !m.intra {
			m.ptype = v
		}
	case sliceB:
		inc := b2i(A != nil && !A.direct16) + b2i(B != nil && !B.direct16)
		v := m.btype
		if m.intra {
			v = 23
		}
		v = c.tree(treeB, v, func(bin func(int) int) int {
			if bin(27+inc) == 0 {
				return 0
			}
			if bin(27+3) == 0 {
				return 1 + bin(27+5)
			}
			bits := bin(27+4) << 3
			bits |= bin(27+5) << 2
			bits |= bin(27+5) << 1
			bits |= bin(27 + 5)
			switch {
			case bits < 8:
				return bits + 3
			case bits == 13:
				return 23
			case bits == 14:
				return 11
			case bits == 15:
				return 22
			}
			bits = bits<<1 | bin(27+5)
			return bits - 4
		})
		m.intra = v == 23
		if !m.intra {
			m.btype = v
		}
	}

	if m.intra {
		return w.intraMB(addr, m, cur, A, B)
	}
	return w.interMB(m, cur, A, B)
}

func (w *walker) intraMB(addr int, m *mbSyn, cur, A, B *mbInfo) error {
	c := w.c
	st := w.hdr.sliceType
	if w.sc && !c.enc {
		inc := b2i(A != nil && A.kind == kindSC) + b2i(B != nil && B.kind == kindSC)
		m.sc = c.d.decision(&w.scs.flag[inc]) == 1
		if m.sc {
			var left, top *[384]byte
			if A != nil && A.kind == kindSC {
				left = &w.scPix[addr-1]
			}
			if B != nil && B.kind == kindSC {
				top = &w.scPix[addr-w.wMbs]
			}
			if err := decodeSC(&c.d, w.scs, left, top, &m.pcm); err != nil {
				return err
			}
			w.scPix[addr] = m.pcm
			cur.kind = kindSC
			// unlike I_PCM, the previous mb_qp_delta carries over
			return nil
		}
	}
	if st == sliceI {
		inc := b2i(A != nil && A.kind != kindINxN) + b2i(B != nil && B.kind != kindINxN)
		m.itype = c.tree(treeI, m.itype, func(bin func(int) int) int {
			return intraType(bin, 3, true, inc)
		})
	} else {
		base := 17
		if st == sliceB {
			base = 32
		}
		m.itype = c.tree(treeISuffix, m.itype, func(bin func(int) int) int {
			return intraType(bin, base, false, 0)
		})
	}
	if m.itype > 25 {
		return errSyntax
	}

	if m.itype == 25 {
		cur.kind = kindPCM
		w.lastDQP = 0
		if c.enc {
			c.e.w.alignZero()
			for _, b := range m.pcm {
				c.e.w.byte(b)
			}
			c.e.init()
			return nil
		}
		r := c.d.r
		for !r.aligned() {
			r.bit()
		}
		for i := range m.pcm {
			m.pcm[i] = byte(r.u(8))
		}
		c.d.init()
		return r.err
	}

	if m.itype == 0 {
		cur.kind = kindINxN
		if w.hdr.pps.transform8x8Mode {
			inc := b2i(A != nil && A.t8x8) + b2i(B != nil && B.t8x8)
			m.t8x8 = c.bin(399+inc, b2i(m.t8x8)) == 1
		}
		cur.t8x8 = m.t8x8
		n := 16
		if m.t8x8 {
			n = 4
		}
		for i := 0; i < n; i++ {
			m.predFlag[i] = c.bin(68, b2i(m.predFlag[i])) == 1
			if !m.predFlag[i] {
				r := m.rem[i]
				v := c.bin(69, r&1)
				v |= c.bin(69, r>>1&1) << 1
				v |= c.bin(69, r>>2&1) << 2
				m.rem[i] = v
			}
		}
	} else {
		cur.kind = kindI16
		t := m.itype - 1
		m.cbp = (t/4)%3<<4 | 15*(t/12)
	}

	if w.chroma {
		cond := func(n *mbInfo) int {
			return b2i(n != nil && (n.kind == kindINxN || n.kind == kindI16) && n.chromaPred != 0)
		}
		v := m.chromaPred
		b := c.bin(64+cond(A)+cond(B), b2i(v > 0))
		if b == 1 {
			if c.bin(67, b2i(v > 1)) == 0 {
				v = 1
			} else if c.bin(67, b2i(v > 2)) == 0 {
				v = 2
			} else {
				v = 3
			}
		} else {
			v = 0
		}
		m.chromaPred = v
		cur.chromaPred = uint8(v)
	}

	if m.itype == 0 {
		if err := w.cbpSyntax(m, cur, A, B); err != nil {
			return err
		}
	}
	cur.cbp = uint8(m.cbp)
	return w.residualPart(m, cur, A, B)
}

// intraType: mb_type I (9.3.2.5, ctxIdx 3..10) or the intra suffix of P/B
// mb_type (17..20, 32..35); -1 is the terminate bin.
func intraType(bin func(int) int, base int, islice bool, inc int) int {
	isl := 0
	if islice {
		isl = 1
		if bin(base+inc) == 0 {
			return 0
		}
		base += 2
	} else if bin(base) == 0 {
		return 0
	}
	if bin(-1) == 1 {
		return 25
	}
	t := 1 + 12*bin(base+1)
	if bin(base+2) == 1 {
		t += 4 + 4*bin(base+2+isl)
	}
	t += 2 * bin(base+3+isl)
	t += bin(base + 3 + 2*isl)
	return t
}

func (w *walker) interMB(m *mbSyn, cur, A, B *mbInfo) error {
	c := w.c
	h := w.hdr
	cur.kind = kindInter
	b := h.sliceType == sliceB
	noSubLess8x8 := true
	var shapes []part
	var preds [4]int
	is8x8 := (!b && m.ptype == 3) || (b && m.btype == 22)

	switch {
	case is8x8:
		for i := 0; i < 4; i++ {
			if b {
				m.sub[i] = c.tree(treeSubB, m.sub[i], func(bin func(int) int) int {
					if bin(36) == 0 {
						return 0
					}
					if bin(37) == 0 {
						return 1 + bin(39)
					}
					t := 3
					if bin(38) == 1 {
						if bin(39) == 1 {
							return 11 + bin(39)
						}
						t += 4
					}
					t += 2 * bin(39)
					t += bin(39)
					return t
				})
				if m.sub[i] > 12 {
					return errSyntax
				}
				preds[i] = bSubPred[m.sub[i]]
				if m.sub[i] == 0 {
					if !h.sps.direct8x8Inference {
						noSubLess8x8 = false
					}
				} else if len(bSubShape[m.sub[i]]) > 1 {
					noSubLess8x8 = false
				}
			} else {
				m.sub[i] = c.tree(treeSubP, m.sub[i], func(bin func(int) int) int {
					if bin(21) == 1 {
						return 0
					}
					if bin(22) == 0 {
						return 1
					}
					if bin(23) == 1 {
						return 2
					}
					return 3
				})
				preds[i] = 1
				if m.sub[i] != 0 {
					noSubLess8x8 = false
				}
			}
		}
		shapes = parts8x8
	case b && m.btype == 0:
		cur.direct16 = true
	case b && m.btype <= 3:
		shapes, preds[0] = parts16x16, m.btype
	case b:
		if m.btype > 21 {
			return errSyntax
		}
		shapes = parts16x8
		if m.btype&1 == 1 {
			shapes = parts8x16
		}
		preds[0], preds[1] = bPairPred[(m.btype-4)/2][0], bPairPred[(m.btype-4)/2][1]
	default:
		switch m.ptype {
		case 0:
			shapes = parts16x16
		case 1:
			shapes = parts16x8
		case 2:
			shapes = parts8x16
		}
		for i := range shapes {
			preds[i] = 1
		}
	}

	// ref_idx
	for l := 0; l < 2; l++ {
		if h.numRefIdx[l] <= 1 {
			continue
		}
		for i, p := range shapes {
			if preds[i]&(1<<uint(l)) == 0 {
				continue
			}
			m.ref[l][i] = w.refIdx(m.ref[l][i], l, p, cur, A, B)
			for y := p.y / 2; y < (p.y+p.h+1)/2; y++ {
				for x := p.x / 2; x < (p.x+p.w+1)/2; x++ {
					cur.ref[l][y*2+x] = int8(min(m.ref[l][i], 127))
				}
			}
		}
	}
	// mvd
	for l := 0; l < 2; l++ {
		for i, p := range shapes {
			if preds[i]&(1<<uint(l)) == 0 {
				continue
			}
			subs := []part{{0, 0, p.w, p.h}}
			if is8x8 {
				if b {
					subs = bSubShape[m.sub[i]]
				} else {
					subs = pSubShape[m.sub[i]]
				}
			}
			for _, s := range subs {
				q := part{p.x + s.x, p.y + s.y, s.w, s.h}
				w.mvd(m, l, q, cur, A, B)
			}
		}
	}

	if err := w.cbpSyntax(m, cur, A, B); err != nil {
		return err
	}
	if m.cbp&15 != 0 && h.pps.transform8x8Mode && noSubLess8x8 && (!b || m.btype != 0 || h.sps.direct8x8Inference) {
		inc := b2i(A != nil && A.t8x8) + b2i(B != nil && B.t8x8)
		m.t8x8 = c.bin(399+inc, b2i(m.t8x8)) == 1
	} else {
		m.t8x8 = false
	}
	cur.t8x8 = m.t8x8
	cur.cbp = uint8(m.cbp)
	return w.residualPart(m, cur, A, B)
}

func (w *walker) refIdx(v, l int, p part, cur, A, B *mbInfo) int {
	bx, by := p.x/2, p.y/2
	var ra, rb int8
	if bx > 0 {
		ra = cur.ref[l][by*2]
	} else if A != nil {
		ra = A.ref[l][by*2+1]
	}
	if by > 0 {
		rb = cur.ref[l][bx]
	} else if B != nil {
		rb = B.ref[l][2+bx]
	}
	ctx := 54 + b2i(ra > 0) + 2*b2i(rb > 0)
	c := w.c
	n := 0
	for {
		if c.bin(ctx, b2i(n < v)) == 0 {
			break
		}
		n++
		if n > 31 {
			return n
		}
		if ctx < 58 {
			ctx = 58
		} else {
			ctx = 59
		}
	}
	return n
}

func (w *walker) mvd(m *mbSyn, l int, p part, cur, A, B *mbInfo) {
	c := w.c
	k := p.y*4 + p.x
	for comp := 0; comp < 2; comp++ {
		sum := 0
		if p.x > 0 {
			sum += int(cur.mvd[l][p.y*4+p.x-1][comp])
		} else if A != nil {
			sum += int(A.mvd[l][p.y*4+3][comp])
		}
		if p.y > 0 {
			sum += int(cur.mvd[l][(p.y-1)*4+p.x][comp])
		} else if B != nil {
			sum += int(B.mvd[l][12+p.x][comp])
		}
		base := 40
		if comp == 1 {
			base = 47
		}
		inc := 0
		if sum > 32 {
			inc = 2
		} else if sum >= 3 {
			inc = 1
		}
		v := m.mvd[l][k][comp]
		a := abs(v)
		n := 0
		if c.bin(base+inc, b2i(a > 0)) == 1 {
			n = 1
			for n < 9 {
				if c.bin(base+3+min(n-1, 3), b2i(a > n)) == 0 {
					break
				}
				n++
			}
			if n >= 9 {
				n += c.expGolomb(3, a-9)
			}
			if n > maxValue {
				c.err = errSyntax
				n = 0
			}
			if c.bypass(b2i(v < 0)) == 1 {
				v = -n
			} else {
				v = n
			}
		} else {
			v = 0
		}
		m.mvd[l][k][comp] = v
		av := uint8(min(abs(v), 70))
		for y := p.y; y < p.y+p.h; y++ {
			for x := p.x; x < p.x+p.w; x++ {
				cur.mvd[l][y*4+x][comp] = av
			}
		}
	}
}

// expGolomb: a k-th order Exp-Golomb suffix in bypass bins (9.3.2.3).
func (c *coder) expGolomb(k int, v int) int {
	if c.enc {
		orig := v
		for {
			if v >= 1<<uint(k) {
				c.e.bypass(1)
				v -= 1 << uint(k)
				k++
			} else {
				c.e.bypass(0)
				for k > 0 {
					k--
					c.e.bypass((v >> uint(k)) & 1)
				}
				return orig
			}
		}
	}
	val := 0
	for c.d.bypass() == 1 {
		val += 1 << uint(k)
		k++
		if k > 30 {
			c.err = errSyntax // no valid value is that long
			return 0
		}
	}
	for k > 0 {
		k--
		val += c.d.bypass() << uint(k)
	}
	return val
}

// cbpSyntax: coded_block_pattern (prefix luma FL, suffix chroma TU).
func (w *walker) cbpSyntax(m *mbSyn, cur, A, B *mbInfo) error {
	c := w.c
	lumaCond := func(n *mbInfo, b8 int) int {
		if n == nil || n.kind == kindPCM {
			return 0
		}
		return b2i(n.cbp>>uint(b8)&1 == 0)
	}
	cbp := m.cbp
	luma := 0
	for b8 := 0; b8 < 4; b8++ {
		var a, bb int
		if b8&1 == 1 {
			a = b2i(luma>>uint(b8-1)&1 == 0)
		} else {
			a = lumaCond(A, b8+1)
		}
		if b8 >= 2 {
			bb = b2i(luma>>uint(b8-2)&1 == 0)
		} else {
			bb = lumaCond(B, b8+2)
		}
		luma |= c.bin(73+a+2*bb, cbp>>uint(b8)&1) << uint(b8)
	}
	chroma := 0
	if w.chroma {
		cc := cbp >> 4
		cond := func(n *mbInfo, two bool) int {
			if n == nil {
				return 0
			}
			if n.kind == kindPCM {
				return 1
			}
			if two {
				return b2i(n.cbp>>4 == 2)
			}
			return b2i(n.cbp>>4 != 0)
		}
		if c.bin(77+cond(A, false)+2*cond(B, false), b2i(cc > 0)) == 1 {
			chroma = 1 + c.bin(77+4+cond(A, true)+2*cond(B, true), b2i(cc > 1))
		}
	}
	m.cbp = luma | chroma<<4
	return nil
}

var (
	sigOff      = [5]int{0, 15, 29, 44, 47}
	absOff      = [5]int{0, 10, 20, 30, 39}
	sig8x8Frame = [63]uint8{0, 1, 2, 3, 4, 5, 5, 4, 4, 3, 3, 4, 4, 4, 5, 5, 4, 4, 4, 4, 3, 3, 6, 7, 7, 7, 8, 9, 10, 9, 8, 7, 7, 6, 11, 12, 13, 11, 6, 7, 8, 9, 14, 10, 9, 8, 6, 11, 12, 13, 11, 6, 9, 14, 10, 9, 11, 12, 13, 11, 14, 10, 12}
	last8x8     = [63]uint8{0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 3, 3, 3, 3, 3, 3, 3, 3, 4, 4, 4, 4, 4, 4, 4, 4, 5, 5, 5, 5, 6, 6, 6, 6, 7, 7, 7, 7, 8, 8, 8}
)

// residualPart: mb_qp_delta and the residual.
func (w *walker) residualPart(m *mbSyn, cur, A, B *mbInfo) error {
	c := w.c
	i16 := m.intra && m.itype >= 1 && m.itype <= 24
	if m.cbp == 0 && !i16 {
		w.lastDQP = 0
		return nil
	}
	// mb_qp_delta
	v := m.qpDelta
	k := 2 * v
	if v > 0 {
		k = 2*v - 1
	} else {
		k = -2 * v
	}
	n := 0
	if c.bin(60+b2i(w.lastDQP != 0), b2i(k > 0)) == 1 {
		n = 1
		ctx := 62
		for {
			if c.bin(ctx, b2i(n < k)) == 0 {
				break
			}
			n++
			ctx = 63
			if n > 104 {
				return errSyntax
			}
		}
	}
	if n&1 == 1 {
		v = (n + 1) / 2
	} else {
		v = -(n / 2)
	}
	m.qpDelta = v
	w.lastDQP = v

	intra := m.intra
	// luma
	if i16 {
		inc := w.dcCond(A, 0, intra) + 2*w.dcCond(B, 0, intra)
		cur.cbfDC[0] = w.block(0, m.lumaDC[:], 16, inc, true)
	}
	for b8 := 0; b8 < 4; b8++ {
		if m.cbp>>uint(b8)&1 == 0 {
			continue
		}
		if m.t8x8 {
			w.block(5, m.luma8[b8][:], 64, 0, false)
			continue
		}
		for b4 := 0; b4 < 4; b4++ {
			blk := b8*4 + b4
			x, y := blkXY(blk)
			var a, b int
			if x > 0 {
				a = w.lumaCond(cur, x-1, y, intra)
			} else {
				a = w.lumaCond(A, 3, y, intra)
			}
			if y > 0 {
				b = w.lumaCond(cur, x, y-1, intra)
			} else {
				b = w.lumaCond(B, x, 3, intra)
			}
			if i16 {
				cur.cbf[y*4+x] = w.block(1, m.luma[blk][:15], 15, a+2*b, true)
			} else {
				cur.cbf[y*4+x] = w.block(2, m.luma[blk][:16], 16, a+2*b, true)
			}
		}
	}
	if !w.chroma {
		return w.err()
	}
	cc := m.cbp >> 4
	if cc != 0 {
		for ch := 0; ch < 2; ch++ {
			inc := w.dcCond(A, 1+ch, intra) + 2*w.dcCond(B, 1+ch, intra)
			cur.cbfDC[1+ch] = w.block(3, m.chromaDC[ch][:], 4, inc, true)
		}
	}
	if cc == 2 {
		for ch := 0; ch < 2; ch++ {
			for b4 := 0; b4 < 4; b4++ {
				x, y := b4&1, b4>>1
				var a, b int
				if x > 0 {
					a = w.chromaCond(cur, ch, x-1, y, intra)
				} else {
					a = w.chromaCond(A, ch, 1, y, intra)
				}
				if y > 0 {
					b = w.chromaCond(cur, ch, x, y-1, intra)
				} else {
					b = w.chromaCond(B, ch, x, 1, intra)
				}
				cur.cbfC[ch][b4] = w.block(4, m.chromaAC[ch][b4][:], 15, a+2*b, true)
			}
		}
	}
	return w.err()
}

func (w *walker) err() error {
	if w.c.enc {
		return nil
	}
	if w.c.err != nil {
		return w.c.err
	}
	return w.c.d.r.err
}

// coded_block_flag conditions (9.3.3.1.1.9)
func (w *walker) dcCond(n *mbInfo, i int, curIntra bool) int {
	if n == nil {
		return b2i(curIntra)
	}
	if n.kind == kindPCM {
		return 1
	}
	if i == 0 {
		return b2i(n.kind == kindI16 && n.cbfDC[0])
	}
	if n.skip || n.cbp>>4 == 0 {
		return 0
	}
	return b2i(n.cbfDC[i])
}

func (w *walker) lumaCond(n *mbInfo, x, y int, curIntra bool) int {
	if n == nil {
		return b2i(curIntra)
	}
	if n.kind == kindPCM {
		return 1
	}
	b8 := (y/2)*2 + x/2
	if n.skip || n.cbp>>uint(b8)&1 == 0 {
		return 0
	}
	if n.t8x8 {
		return 1
	}
	return b2i(n.cbf[y*4+x])
}

func (w *walker) chromaCond(n *mbInfo, ch, x, y int, curIntra bool) int {
	if n == nil {
		return b2i(curIntra)
	}
	if n.kind == kindPCM {
		return 1
	}
	if n.skip || n.cbp>>4 != 2 {
		return 0
	}
	return b2i(n.cbfC[ch][y*2+x])
}

// block: residual_block_cabac; returns coded_block_flag.
func (w *walker) block(cat int, coef []int32, maxNum int, inc int, hasCBF bool) bool {
	c := w.c
	coef = coef[:maxNum]
	last := -1
	if c.enc {
		for i, v := range coef {
			if v != 0 {
				last = i
			}
		}
	} else {
		for i := range coef {
			coef[i] = 0
		}
	}
	if hasCBF {
		if c.bin(85+4*cat+inc, b2i(last >= 0)) == 0 {
			return false
		}
	}
	var sig [64]bool
	i := 0
	for ; i < maxNum-1; i++ {
		var sctx, lctx int
		if cat == 5 {
			sctx, lctx = 402+int(sig8x8Frame[i]), 417+int(last8x8[i])
		} else {
			sctx, lctx = 105+sigOff[cat]+i, 166+sigOff[cat]+i
		}
		if c.bin(sctx, b2i(c.enc && coef[i] != 0)) == 1 {
			sig[i] = true
			if c.bin(lctx, b2i(i == last)) == 1 {
				break
			}
		}
	}
	if i == maxNum-1 {
		sig[i] = true
	}
	base := 227 + absOff[min(cat, 4)]
	if cat == 5 {
		base = 426
	}
	gt1, eq1 := 0, 0
	for j := maxNum - 1; j >= 0; j-- {
		if !sig[j] {
			continue
		}
		v := int(coef[j])
		a := abs(v) - 1
		inc0 := 0
		if gt1 == 0 {
			inc0 = min(4, 1+eq1)
		}
		n := 0
		if c.bin(base+inc0, b2i(a > 0)) == 1 {
			ctx := base + 5 + min(4-b2i(cat == 3), gt1)
			n = 1
			for n < 14 {
				if c.bin(ctx, b2i(a > n)) == 0 {
					break
				}
				n++
			}
			if n == 14 {
				n += c.expGolomb(0, a-14)
			}
			if n > maxValue {
				c.err = errSyntax
				n = 0
			}
		}
		lvl := n + 1
		if c.bypass(b2i(v < 0)) == 1 {
			lvl = -lvl
		}
		coef[j] = int32(lvl)
		if n == 0 {
			eq1++
		} else {
			gt1++
		}
	}
	return true
}
