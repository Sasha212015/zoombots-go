package h264sc

import "sync"

// ctxState is a CABAC context variable.
type ctxState struct{ p, mps uint8 }

// stateFromByte reads FFmpeg's (and Zoom's) form, 2*pStateIdx + valMPS.
func stateFromByte(b byte) ctxState { return ctxState{p: b >> 1, mps: b & 1} }

// initContexts sets the 1024 standard contexts for a slice (9.3.1.1).
func initContexts(st *[1024]ctxState, initType, qp int) {
	if qp < 0 {
		qp = 0
	} else if qp > 51 {
		qp = 51
	}
	tab := &ctxInit[initType]
	for i := range st {
		m, n := int(tab[i][0]), int(tab[i][1])
		pre := ((m * qp) >> 4) + n
		if pre < 1 {
			pre = 1
		} else if pre > 126 {
			pre = 126
		}
		if pre <= 63 {
			st[i] = ctxState{p: uint8(63 - pre), mps: 0}
		} else {
			st[i] = ctxState{p: uint8(pre - 64), mps: 1}
		}
	}
}

// cabacDec is the arithmetic decoding engine (9.3.1.2, 9.3.3.2).
type cabacDec struct {
	r        *bitReader
	rng, off uint32
}

func (d *cabacDec) init() {
	d.rng = 510
	d.off = d.r.u(9)
}

func (d *cabacDec) decision(s *ctxState) int {
	lps := uint32(rangeTabLPS[s.p][(d.rng>>6)&3])
	d.rng -= lps
	var bin int
	if d.off >= d.rng {
		bin = int(1 - s.mps)
		d.off -= d.rng
		d.rng = lps
		if s.p == 0 {
			s.mps = 1 - s.mps
		}
		s.p = transIdxLPS[s.p]
	} else {
		bin = int(s.mps)
		s.p = transIdxMPS[s.p]
	}
	for d.rng < 256 {
		d.rng <<= 1
		d.off = d.off<<1 | d.r.bit()
	}
	return bin
}

func (d *cabacDec) bypass() int {
	d.off = d.off<<1 | d.r.bit()
	if d.off >= d.rng {
		d.off -= d.rng
		return 1
	}
	return 0
}

func (d *cabacDec) terminate() int {
	d.rng -= 2
	if d.off >= d.rng {
		return 1
	}
	for d.rng < 256 {
		d.rng <<= 1
		d.off = d.off<<1 | d.r.bit()
	}
	return 0
}

// cabacEnc is the arithmetic encoding engine (9.3.4).
type cabacEnc struct {
	w           *bitWriter
	low, rng    uint32
	outstanding int
	first       bool
}

func (e *cabacEnc) init() {
	e.low, e.rng = 0, 510
	e.outstanding = 0
	e.first = true
}

func (e *cabacEnc) putBit(b uint32) {
	if e.first {
		e.first = false
	} else {
		e.w.bit(b)
	}
	for ; e.outstanding > 0; e.outstanding-- {
		e.w.bit(1 - b)
	}
}

func (e *cabacEnc) renorm() {
	for e.rng < 256 {
		if e.low < 256 {
			e.putBit(0)
		} else if e.low >= 512 {
			e.low -= 512
			e.putBit(1)
		} else {
			e.low -= 256
			e.outstanding++
		}
		e.rng <<= 1
		e.low <<= 1
	}
}

func (e *cabacEnc) decision(s *ctxState, bin int) {
	lps := uint32(rangeTabLPS[s.p][(e.rng>>6)&3])
	e.rng -= lps
	if uint8(bin) != s.mps {
		e.low += e.rng
		e.rng = lps
		if s.p == 0 {
			s.mps = 1 - s.mps
		}
		s.p = transIdxLPS[s.p]
	} else {
		s.p = transIdxMPS[s.p]
	}
	e.renorm()
}

func (e *cabacEnc) bypass(bin int) {
	e.low <<= 1
	if bin != 0 {
		e.low += e.rng
	}
	if e.low >= 1024 {
		e.putBit(1)
		e.low -= 1024
	} else if e.low < 512 {
		e.putBit(0)
	} else {
		e.low -= 512
		e.outstanding++
	}
}

func (e *cabacEnc) terminate(bin int) {
	e.rng -= 2
	if bin != 0 {
		e.low += e.rng
		e.flush()
	} else {
		e.renorm()
	}
}

// flush ends the arithmetic code; its last written bit is 1 (the
// rbsp_stop_one_bit at the end of a slice).
func (e *cabacEnc) flush() {
	e.rng = 2
	e.renorm()
	e.putBit((e.low >> 9) & 1)
	e.w.bits(((e.low>>7)&3)|1, 2)
}

// coder runs the syntax in either direction: decoding, each call returns
// the decoded bin and ignores its argument; encoding, it writes and
// returns the argument.
type coder struct {
	enc bool
	d   cabacDec
	e   cabacEnc
	st  [1024]ctxState
	err error // decoding: a value out of range (the slice is invalid)
}

func (c *coder) bin(ctx int, b int) int {
	if c.enc {
		c.e.decision(&c.st[ctx], b)
		return b
	}
	return c.d.decision(&c.st[ctx])
}

func (c *coder) binS(s *ctxState, b int) int {
	if c.enc {
		c.e.decision(s, b)
		return b
	}
	return c.d.decision(s)
}

func (c *coder) bypass(b int) int {
	if c.enc {
		c.e.bypass(b)
		return b
	}
	return c.d.bypass()
}

func (c *coder) terminate(b int) int {
	if c.enc {
		c.e.terminate(b)
		return b
	}
	return c.d.terminate()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// tree runs a binarization written as a decoding procedure: bin(ctx)
// returns the next bin, ctx < 0 meaning a terminate bin. Encoding, the bins
// that make the procedure return v are found once and cached.
func (c *coder) tree(id int, v int, f func(bin func(ctx int) int) int) int {
	if !c.enc {
		return f(func(ctx int) int {
			if ctx < 0 {
				return c.d.terminate()
			}
			return c.d.decision(&c.st[ctx])
		})
	}
	path := treePath(id, v, f)
	i := 0
	return f(func(ctx int) int {
		b := int(path[i])
		i++
		if ctx < 0 {
			c.e.terminate(b)
		} else {
			c.e.decision(&c.st[ctx], b)
		}
		return b
	})
}

var (
	treeMu    sync.Mutex
	treePaths = map[[2]int][]int8{}
)

func treePath(id, v int, f func(bin func(ctx int) int) int) []int8 {
	treeMu.Lock()
	defer treeMu.Unlock()
	if p, ok := treePaths[[2]int{id, v}]; ok {
		return p
	}
	queue := [][]int8{{}}
	for len(queue) > 0 && len(queue[0]) <= 16 {
		p := queue[0]
		queue = queue[1:]
		i, over := 0, false
		got := f(func(int) int {
			if i < len(p) {
				i++
				return int(p[i-1])
			}
			over = true
			return 0
		})
		if over {
			queue = append(queue, append(append([]int8(nil), p...), 0), append(append([]int8(nil), p...), 1))
			continue
		}
		if got == v && i == len(p) {
			treePaths[[2]int{id, v}] = p
			return p
		}
	}
	panic("h264sc: no binarization for value")
}
