package h264sc

import (
	"bytes"
	"io/ioutil"
	"testing"
)

// fuzzStream reads the committed synthetic share: its parameter-set NAL
// units (SPS, PPS, as Annex B) and its slice NAL units.
func fuzzStream(f *testing.F) (params []byte, slices [][]byte, aus [][]byte) {
	b, err := ioutil.ReadFile("../ffmpeg/testdata/text.h264")
	if err != nil {
		f.Fatal(err)
	}
	for _, nal := range splitAnnexB(b) {
		switch nal[0] & 31 {
		case 7, 8:
			params = append(append(params, 0, 0, 0, 1), nal...)
		case 1, 5:
			slices = append(slices, nal)
		}
	}
	return params, slices, accessUnits(b)
}

// plainRoundTrip: converted output is plain H.264, which re-encodes to
// itself with a Plain converter.
func plainRoundTrip(t *testing.T, params, out []byte) {
	t.Helper()
	p := NewConverter()
	p.Plain = true
	if params != nil {
		if _, err := p.Convert(params); err != nil {
			t.Fatalf("plain converter rejects the parameter sets: %v", err)
		}
	}
	again, err := p.Convert(out)
	if err != nil {
		t.Fatalf("converted output does not re-convert as plain H.264: %v\nout %x", err, out)
	}
	if !bytes.Equal(again, out) {
		t.Fatalf("plain re-conversion differs\nout   %x\nagain %x", out, again)
	}
}

// One slice NAL unit (fuzzed) after the stream's own SPS and PPS, so the
// fuzzer gets past the parameter sets into the slice data.
func FuzzConvertSlice(f *testing.F) {
	params, slices, _ := fuzzStream(f)
	for _, s := range slices {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, nal []byte) {
		if len(nal) == 0 || len(nal) > 1<<16 {
			return
		}
		c := NewConverter()
		if _, err := c.Convert(params); err != nil {
			t.Fatal(err)
		}
		au := append([]byte{0, 0, 0, 1}, nal...)
		out, err := c.Convert(au)
		if err != nil {
			return
		}
		plainRoundTrip(t, params, out)
	})
}

// A whole access unit, parameter sets included, on a fresh converter.
func FuzzConvertAU(f *testing.F) {
	_, _, aus := fuzzStream(f)
	for _, au := range aus {
		f.Add(au)
	}
	f.Add(append(append([]byte(nil), aus[0]...), aus[1]...))
	f.Fuzz(func(t *testing.T, au []byte) {
		if len(au) > 1<<16 {
			return
		}
		c := NewConverter()
		out, err := c.Convert(au)
		if err != nil {
			return
		}
		plainRoundTrip(t, nil, out)
	})
}

// A NAL unit as produced by an encoder: no 00 00 0x (x <= 2) and every
// 00 00 03 followed by a byte <= 3 (or nothing).
func validNAL(b []byte) bool {
	// a trailing 00 00 03 (as before cabac_zero_words) is dropped by unescape
	if n := len(b); n >= 3 && b[n-3] == 0 && b[n-2] == 0 && b[n-1] == 3 {
		return false
	}
	for i := 0; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 {
			if b[i+2] <= 2 {
				return false
			}
			if b[i+2] == 3 && i+3 < len(b) && b[i+3] > 3 {
				return false
			}
		}
	}
	return true
}

func FuzzEscape(f *testing.F) {
	_, slices, _ := fuzzStream(f)
	for _, s := range slices {
		f.Add(s)
	}
	f.Add([]byte{0, 0, 0, 0, 3, 0, 0, 3, 0, 0, 1, 0, 0, 2})
	f.Fuzz(func(t *testing.T, b []byte) {
		if got := unescape(escape(b)); !bytes.Equal(got, b) {
			t.Fatalf("unescape(escape(%x)) = %x", b, got)
		}
		e := escape(b)
		for i := 0; i+2 < len(e); i++ {
			if e[i] == 0 && e[i+1] == 0 && e[i+2] <= 2 {
				t.Fatalf("escape(%x) = %x has a start code emulation at %d", b, e, i)
			}
		}
		if validNAL(b) {
			if got := escape(unescape(b)); !bytes.Equal(got, b) {
				t.Fatalf("escape(unescape(%x)) = %x", b, got)
			}
		}
	})
}

func FuzzSplitAnnexB(f *testing.F) {
	_, _, aus := fuzzStream(f)
	for _, au := range aus {
		f.Add(au)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		nals := splitAnnexB(b)
		// joining escaped NAL units with start codes splits back to them
		var j []byte
		var want [][]byte
		for _, n := range nals {
			n = trimZeros(n)
			if len(n) == 0 {
				continue
			}
			e := escape(n)
			want = append(want, e)
			j = append(append(j, 0, 0, 0, 1), e...)
		}
		got := splitAnnexB(j)
		if len(got) != len(want) {
			t.Fatalf("%d NAL units, want %d", len(got), len(want))
		}
		for i := range got {
			if !bytes.Equal(got[i], want[i]) {
				t.Fatalf("NAL %d: %x, want %x", i, got[i], want[i])
			}
		}
	})
}

func FuzzParseParams(f *testing.F) {
	params, slices, _ := fuzzStream(f)
	nals := splitAnnexB(params)
	f.Add(unescape(nals[0]), unescape(nals[1]), unescape(slices[0]))
	f.Fuzz(func(t *testing.T, spsB, ppsB, slice []byte) {
		if len(spsB)+len(ppsB)+len(slice) > 1<<12 {
			return
		}
		s, err := parseSPS(spsB)
		if err != nil {
			return
		}
		spss := map[int]*sps{s.id: s}
		p, err := parsePPS(ppsB, spss)
		if err != nil {
			return
		}
		ppss := map[int]*pps{p.id: p}
		if len(slice) == 0 {
			return
		}
		h, err := parseSliceHeader(slice, int(slice[0]&31), int(slice[0]>>5&3), spss, ppss)
		if err != nil {
			return
		}
		if h.headerBits > 8*len(slice) {
			t.Fatalf("header of %d bits in %d bytes without error", h.headerBits, len(slice))
		}
	})
}

// The CABAC engines against each other, driven by fuzzer bytes: each byte
// is an op (decision on one of 8 contexts, bypass, terminate), and after a
// terminate = 1 a raw byte follows, as I_PCM.
func FuzzCabac(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 0xff, 0x80, 0x40})
	f.Add(bytes.Repeat([]byte{0x11, 0x22, 0x91, 0xa3, 0xfe}, 50))
	f.Fuzz(func(t *testing.T, prog []byte) {
		if len(prog) < 1 || len(prog) > 1<<14 {
			return
		}
		type op struct{ kind, ctx, bin int }
		var st [8]ctxState
		for i := range st {
			st[i] = ctxState{p: prog[0] >> 2 % 63, mps: uint8(i & 1)}
		}
		var ops []op
		for _, b := range prog[1:] {
			switch k := b >> 4; {
			case k < 10:
				ops = append(ops, op{0, int(b & 7), int(b >> 3 & 1)})
			case k < 14:
				ops = append(ops, op{1, 0, int(b & 1)})
			case k < 15:
				ops = append(ops, op{2, 0, 0})
			default:
				ops = append(ops, op{2, 0, 1})
			}
		}
		ops = append(ops, op{2, 0, 1})
		init := st

		w := &bitWriter{}
		var e cabacEnc
		e.w = w
		e.init()
		for i, o := range ops {
			switch o.kind {
			case 0:
				e.decision(&st[o.ctx], o.bin)
			case 1:
				e.bypass(o.bin)
			case 2:
				e.terminate(o.bin)
				if o.bin == 1 {
					w.alignZero()
					w.byte(byte(i))
					e.init()
				}
			}
		}
		r := &bitReader{b: w.b}
		var d cabacDec
		d.r = r
		d.init()
		st = init
		for i, o := range ops {
			var got int
			switch o.kind {
			case 0:
				got = d.decision(&st[o.ctx])
			case 1:
				got = d.bypass()
			case 2:
				got = d.terminate()
			}
			if got != o.bin {
				t.Fatalf("op %d (kind %d): got %d, want %d", i, o.kind, got, o.bin)
			}
			if o.kind == 2 && o.bin == 1 {
				for !r.aligned() {
					if r.bit() != 0 {
						t.Fatalf("op %d: alignment bit not 0", i)
					}
				}
				if b := byte(r.u(8)); b != byte(i) {
					t.Fatalf("op %d: raw byte %d, want %d", i, b, byte(i))
				}
				if i < len(ops)-1 {
					d.init()
				}
			}
		}
		if r.pos != 8*len(w.b) || r.err != nil {
			t.Fatalf("read %d of %d bits (%v)", r.pos, 8*len(w.b), r.err)
		}
	})
}

// The slice data alone: the header (through cabac_alignment_one_bit) of
// one of the stream's slices, chosen by the first byte, then fuzzed bytes,
// so every input reaches the macroblock layer.
func FuzzConvertSliceData(f *testing.F) {
	params, slices, _ := fuzzStream(f)
	c := NewConverter()
	if _, err := c.Convert(params); err != nil {
		f.Fatal(err)
	}
	var heads [][]byte
	for i, s := range slices {
		rbsp := unescape(s)
		h, err := parseSliceHeader(rbsp, int(s[0]&31), int(s[0]>>5&3), c.sps, c.pps)
		if err != nil {
			f.Fatal(err)
		}
		n := (h.headerBits + 7) / 8
		heads = append(heads, rbsp[:n])
		f.Add(append([]byte{byte(i)}, rbsp[n:]...))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 || len(data) > 1<<16 {
			return
		}
		rbsp := append(append([]byte(nil), heads[int(data[0])%len(heads)]...), data[1:]...)
		c := NewConverter()
		if _, err := c.Convert(params); err != nil {
			t.Fatal(err)
		}
		out, err := c.Convert(append([]byte{0, 0, 0, 1}, escape(rbsp)...))
		if err != nil {
			return
		}
		plainRoundTrip(t, params, out)
	})
}

// coder.expGolomb, encoded then decoded (k as in the syntax: 0 or 3).
func FuzzExpGolomb(f *testing.F) {
	f.Add(uint8(0), uint32(0))
	f.Add(uint8(3), uint32(1000))
	f.Add(uint8(0), uint32(1<<20))
	f.Add(uint8(0), uint32(1<<31-1)) // past the decoder's k > 30 cap
	f.Fuzz(func(t *testing.T, k uint8, v uint32) {
		kk := int(k%2) * 3
		val := int(v)
		ec := &coder{enc: true}
		w := &bitWriter{}
		ec.e.w = w
		ec.e.init()
		ec.expGolomb(kk, val)
		ec.e.terminate(1)
		w.alignZero()
		dc := &coder{}
		dc.d.r = &bitReader{b: w.b}
		dc.d.init()
		got := dc.expGolomb(kk, 0)
		// The decoder rejects codes whose prefix reaches k > 30 (no valid
		// value is that long); the rest must round-trip.
		k2, rest := kk, val
		for rest >= 1<<uint(k2) {
			rest -= 1 << uint(k2)
			k2++
		}
		if k2 > 30 {
			if dc.err == nil {
				t.Fatalf("expGolomb k=%d: %d decoded without error", kk, val)
			}
			return
		}
		if dc.err != nil || got != val || dc.d.terminate() != 1 {
			t.Fatalf("expGolomb k=%d: encoded %d, decoded %d (%v)", kk, val, got, dc.err)
		}
	})
}

// reencodePlain decodes a plain CABAC slice NAL unit into its macroblocks,
// lets edit change them, and encodes them again: a way to build plain
// slices with chosen syntax values.
func reencodePlain(c *Converter, nal []byte, edit func(addr int, m *mbSyn)) ([]byte, error) {
	rbsp := unescape(nal)
	typ := int(nal[0] & 31)
	h, err := parseSliceHeader(rbsp, typ, int(nal[0]>>5&3), c.sps, c.pps)
	if err != nil {
		return nil, err
	}
	total := h.sps.widthMbs * h.sps.heightMbs
	r := &bitReader{b: rbsp, pos: h.headerBits}
	for !r.aligned() {
		r.bit()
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
	dec := walker{c: dc, info: make([]mbInfo, total), hdr: h, wMbs: h.sps.widthMbs, slice: 1, chroma: true}
	enc := walker{c: ec, info: make([]mbInfo, total), hdr: h, wMbs: h.sps.widthMbs, slice: 1, chroma: true}
	for addr := h.firstMb; addr < total; addr++ {
		var m mbSyn
		if err := dec.macroblock(addr, &m); err != nil {
			return nil, err
		}
		edit(addr, &m)
		if err := enc.macroblock(addr, &m); err != nil {
			return nil, err
		}
		end := dc.d.terminate()
		ec.e.terminate(end)
		if end == 1 {
			break
		}
	}
	w.alignZero()
	return append([]byte{nal[0]}, escape(w.b[1:])...), nil
}

// Plain H.264 slices (as zoomer itself sends): a Plain converter's output
// re-converts to itself. Seeds: the stream's converted slices, and the P
// slice with motion vector differences too large for the decoder's
// Exp-Golomb cap.
func FuzzConvertPlain(f *testing.F) {
	params, slices, _ := fuzzStream(f)
	for _, s := range slices {
		c := NewConverter()
		c.Convert(params)
		out, err := c.Convert(append([]byte{0, 0, 0, 1}, s...))
		if err != nil {
			f.Fatal(err)
		}
		nal := splitAnnexB(out)[0]
		f.Add(nal)
		if nal[0]&31 != 1 {
			continue
		}
		p := NewConverter()
		p.Plain = true
		p.Convert(params)
		for _, big := range []int{1<<31 - 1, 1 << 31, 1<<31 + 12345} {
			done := false
			b, err := reencodePlain(p, nal, func(addr int, m *mbSyn) {
				if !done && !m.skip && !m.intra {
					m.mvd[0][0][0] = big
					done = true
				}
			})
			if err != nil {
				f.Fatal(err)
			}
			if !done {
				f.Fatal("no inter macroblock to edit")
			}
			f.Add(b)
		}
	}
	f.Fuzz(func(t *testing.T, nal []byte) {
		if len(nal) == 0 || len(nal) > 1<<16 {
			return
		}
		c := NewConverter()
		c.Plain = true
		if _, err := c.Convert(params); err != nil {
			t.Fatal(err)
		}
		out, err := c.Convert(append([]byte{0, 0, 0, 1}, nal...))
		if err != nil {
			return
		}
		plainRoundTrip(t, params, out)
	})
}
