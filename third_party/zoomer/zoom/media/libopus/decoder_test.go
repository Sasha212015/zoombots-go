package libopus

import (
	"math"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"gopkg.in/hraban/opus.v2"
)

const frame = SampleRate / 50 // 20 ms

func encodeTone(t *testing.T, frames int) [][]byte {
	t.Helper()
	enc, err := opus.NewEncoder(SampleRate, Channels, opus.AppVoIP)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	pcm := make([]int16, frame)
	for f := 0; f < frames; f++ {
		for i := range pcm {
			pcm[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(f*frame+i)/SampleRate))
		}
		buf := make([]byte, 1000)
		n, err := enc.Encode(pcm, buf)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, buf[:n])
	}
	return out
}

// Loss is concealed in place; a gap without loss (Zoom's DTX) stays a gap
// in the PTS for the sink to fill.
func TestDecoderConcealsLossKeepsGaps(t *testing.T) {
	packets := encodeTone(t, 10)
	var got []*media.AudioFrame
	d := NewDecoder(media.AudioFunc(func(f *media.AudioFrame) error { got = append(got, f); return nil }))
	write := func(i, dropped int) {
		ts := uint32(1000 + i*frame)
		p := &media.Packet{Source: media.Source{Kind: media.Audio, SSRC: 7}, Codec: media.Opus, Data: packets[i],
			RTPTimestamp: ts, PTS: time.Duration(i) * 20 * time.Millisecond, Dropped: dropped}
		if err := d.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	write(0, 0)
	write(1, 0)
	write(3, 1) // packet 2 lost -> one frame concealed
	write(4, 0)
	write(9, 0) // 80 ms gap without loss
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	var pts []time.Duration
	for _, f := range got {
		if f.Samples() != frame {
			t.Fatalf("frame of %d samples", f.Samples())
		}
		pts = append(pts, f.PTS/time.Millisecond)
	}
	want := []time.Duration{0, 20, 40, 60, 80, 180}
	if len(pts) != len(want) {
		t.Fatalf("PTS %v, want %v", pts, want)
	}
	for i := range want {
		if pts[i] != want[i] {
			t.Fatalf("PTS %v, want %v", pts, want)
		}
	}
	if d.Concealed != frame || d.BadPackets != 0 {
		t.Errorf("concealed=%d bad=%d", d.Concealed, d.BadPackets)
	}
	var energy float64
	for _, v := range got[1].PCM {
		energy += float64(v) * float64(v)
	}
	if rms := math.Sqrt(energy / frame); rms < 1000 {
		t.Errorf("decoded tone too quiet: rms=%.0f", rms)
	}
}
