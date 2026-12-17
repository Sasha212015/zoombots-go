package libopus

import (
	"math"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

func TestEncoderRoundTrip(t *testing.T) {
	var pkts []*media.Packet
	enc, err := NewEncoder(media.PacketFunc(func(p *media.Packet) error { pkts = append(pkts, p); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]int16, 48000)
	for i := range pcm {
		pcm[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/48000))
	}
	// odd-sized chunks: the encoder buffers to 20 ms packets
	for i := 0; i < len(pcm); i += 700 {
		end := i + 700
		if end > len(pcm) {
			end = len(pcm)
		}
		if err := enc.WriteAudio(&media.AudioFrame{PTS: time.Duration(i) * time.Second / 48000, SampleRate: 48000, Channels: 1, PCM: pcm[i:end]}); err != nil {
			t.Fatal(err)
		}
	}
	enc.Close()
	if len(pkts) != 50 || pkts[1].PTS != 20*time.Millisecond || pkts[0].Codec != media.Opus {
		t.Fatalf("%d packets, PTS %v", len(pkts), pkts[1].PTS)
	}
	var out []int16
	dec := NewDecoder(media.AudioFunc(func(f *media.AudioFrame) error { out = append(out, f.PCM...); return nil }))
	for i, p := range pkts {
		p.SSRC, p.RTPTimestamp = 1, uint32(i*960)
		dec.WritePacket(p)
	}
	k := 2 * math.Cos(2*math.Pi*440/48000)
	var s1, s2 float64
	for _, v := range out[4800:43200] {
		s := float64(v) + k*s1 - s2
		s2, s1 = s1, s
	}
	if p := s1*s1 + s2*s2 - k*s1*s2; p < 1e12 {
		t.Fatalf("no 440 Hz tone after the round trip (%g)", p)
	}
}
