package h264sc

import (
	"math/rand"
	"testing"
)

// The engines against each other, including the bit position after a
// terminate (I_PCM data follows it): random decisions, bypass bins and
// terminates, with raw bytes after every terminate = 1.
func TestCabacRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	type op struct {
		kind, ctx, bin int
	}
	for round := 0; round < 200; round++ {
		var ops []op
		for i := 0; i < 1+rng.Intn(3000); i++ {
			switch k := rng.Intn(20); {
			case k < 14:
				// skewed, so the contexts adapt
				b := 0
				if rng.Intn(10) < 2+rng.Intn(2)*6 {
					b = 1
				}
				ops = append(ops, op{0, rng.Intn(8), b})
			case k < 18:
				ops = append(ops, op{1, 0, rng.Intn(2)})
			case k < 19:
				ops = append(ops, op{2, 0, 0})
			default:
				ops = append(ops, op{2, 0, 1}) // then a raw byte, as I_PCM
			}
		}
		ops = append(ops, op{2, 0, 1})

		w := &bitWriter{}
		var e cabacEnc
		e.w = w
		e.init()
		var st [8]ctxState
		for i := range st {
			st[i] = ctxState{p: uint8(rng.Intn(63)), mps: uint8(rng.Intn(2))}
		}
		init := st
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
		// the last raw byte is followed by nothing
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
				t.Fatalf("round %d op %d (kind %d): got %d, want %d", round, i, o.kind, got, o.bin)
			}
			if o.kind == 2 && o.bin == 1 {
				for !r.aligned() {
					if r.bit() != 0 {
						t.Fatalf("round %d op %d: alignment bit not 0", round, i)
					}
				}
				if b := byte(r.u(8)); b != byte(i) {
					t.Fatalf("round %d op %d: raw byte %d, want %d (bit position off)", round, i, b, byte(i))
				}
				if i < len(ops)-1 {
					d.init()
				}
			}
		}
		if r.pos != 8*len(w.b) || r.err != nil {
			t.Fatalf("round %d: read %d of %d bits (%v)", round, r.pos, 8*len(w.b), r.err)
		}
	}
}
