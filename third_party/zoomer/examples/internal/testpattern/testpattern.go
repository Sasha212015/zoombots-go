// Package testpattern makes the moving picture the send examples show.
package testpattern

import (
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// Bars returns frame k: colour bars scrolling left with a white square
// bouncing across them.
func Bars(w, h, k int, pts time.Duration) *media.VideoFrame {
	f := &media.VideoFrame{PTS: pts, Width: w, Height: h, Y: make([]byte, w*h), U: make([]byte, w*h/4), V: make([]byte, w*h/4)}
	bars := [][3]byte{{235, 128, 128}, {210, 16, 146}, {170, 166, 16}, {145, 54, 34}, {106, 202, 222}, {81, 90, 240}, {41, 240, 110}, {16, 128, 128}}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			b := bars[((x+4*k)*len(bars)/w)%len(bars)]
			f.Y[y*w+x] = b[0]
			if y%2 == 0 && x%2 == 0 {
				f.U[(y/2)*(w/2)+x/2], f.V[(y/2)*(w/2)+x/2] = b[1], b[2]
			}
		}
	}
	s := h / 4
	px := (k * 6) % (2 * (w - s))
	if px > w-s {
		px = 2*(w-s) - px
	}
	py := (h - s) / 2
	for y := py; y < py+s; y++ {
		for x := px; x < px+s; x++ {
			f.Y[y*w+x] = 235
			f.U[(y/2)*(w/2)+x/2], f.V[(y/2)*(w/2)+x/2] = 128, 128
		}
	}
	return f
}
