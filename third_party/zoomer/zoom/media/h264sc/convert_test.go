package h264sc

import (
	"crypto/md5"
	"encoding/hex"
	"io/ioutil"
	"os"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// accessUnits splits an Annex B stream into access units at each slice
// with first_mb_in_slice 0 (SPS/PPS/SEI go with the next picture).
func accessUnits(b []byte) [][]byte {
	var aus [][]byte
	var cur []byte
	seenSlice := false
	for _, nal := range splitAnnexB(b) {
		typ := nal[0] & 31
		firstMB0 := (typ == 1 || typ == 5) && len(nal) > 1 && nal[1]&0x80 != 0
		if (firstMB0 || typ == 7 || typ == 9) && seenSlice {
			aus = append(aus, cur)
			cur, seenSlice = nil, false
		}
		if typ == 1 || typ == 5 {
			seenSlice = true
		}
		cur = append(append(cur, 0, 0, 0, 1), nal...)
	}
	if len(cur) > 0 {
		aus = append(aus, cur)
	}
	return aus
}

// The committed synthetic share (Zoom's encoder, screen-content
// macroblocks): the conversion is pinned. That it decodes like Zoom's
// stream is checked with FFmpeg in zoom/media/ffmpeg
// (TestConverterMatchesScreenContentDecoder).
func TestConvertText(t *testing.T) {
	b, err := ioutil.ReadFile("../ffmpeg/testdata/text.h264")
	if err != nil {
		t.Fatal(err)
	}
	c := NewConverter()
	h := md5.New()
	aus := accessUnits(b)
	if len(aus) != 2 {
		t.Fatalf("%d access units, want 2", len(aus))
	}
	for i, au := range aus {
		out, err := c.Convert(au)
		if err != nil {
			t.Fatalf("access unit %d: %v", i, err)
		}
		h.Write(out)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != "4a2741b79428941a5b28e79f3eed0ba5" {
		t.Fatalf("conversion md5 %s", got)
	}
}

// With H264SC_STREAM (a Zoom share, Annex B): how fast.
func TestConvertSpeed(t *testing.T) {
	path := os.Getenv("H264SC_STREAM")
	if path == "" {
		t.Skip("set H264SC_STREAM")
	}
	b, err := ioutil.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	aus := accessUnits(b)
	c := NewConverter()
	start := time.Now()
	out := 0
	for i, au := range aus {
		o, err := c.Convert(au)
		if err != nil {
			t.Fatalf("access unit %d: %v", i, err)
		}
		out += len(o)
	}
	d := time.Since(start)
	t.Logf("%d access units in %v (%.1f ms each, %.0f per second); %d -> %d bytes",
		len(aus), d, float64(d.Microseconds())/1000/float64(len(aus)), float64(len(aus))/d.Seconds(), len(b), out)
}

func TestPacketConverter(t *testing.T) {
	b, err := ioutil.ReadFile("../ffmpeg/testdata/text.h264")
	if err != nil {
		t.Fatal(err)
	}
	var got []*media.Packet
	p := NewPacketConverter(media.PacketFunc(func(pkt *media.Packet) error {
		got = append(got, pkt)
		return nil
	}))
	src := media.Source{Kind: media.Share, SSRC: 0x01000403, UserID: 0x01000400}
	for _, au := range accessUnits(b) {
		if err := p.WritePacket(&media.Packet{Source: src, Codec: media.ZoomShare, Data: au}); err != nil {
			t.Fatal(err)
		}
	}
	opus := &media.Packet{Source: media.Source{Kind: media.Audio}, Codec: media.Opus, Data: []byte{1, 2, 3}}
	p.WritePacket(opus)
	// a damaged access unit is dropped
	p.WritePacket(&media.Packet{Source: src, Codec: media.ZoomShare, Data: []byte{0, 0, 0, 1, 0x41, 0x9a, 0xff}})
	if len(got) != 3 || got[2] != opus || p.Failed != 1 {
		t.Fatalf("%d packets out, %d failed", len(got), p.Failed)
	}
	h := md5.New()
	for _, pkt := range got[:2] {
		if pkt.Codec != media.H264 || pkt.Source != src {
			t.Fatalf("packet %v %v", pkt.Codec, pkt.Source)
		}
		h.Write(pkt.Data)
	}
	if hex.EncodeToString(h.Sum(nil)) != "4a2741b79428941a5b28e79f3eed0ba5" {
		t.Fatal("conversion differs")
	}
}

// Damaged parameter sets are errors, quickly: found by fuzzing, a picture
// of 2^31 x 2^31 macroblocks panicked (make) and 2^14 x 2^14 allocated
// about 155 GB; huge Exp-Golomb values as bit counts or loop counts took
// seconds.
func TestConvertRejectsHugeParameters(t *testing.T) {
	huge, _ := hex.DecodeString("000000016742001eda0000030000800000030100000300010000030003a00000000168ee38800000000101888680")
	// log2_max_frame_num_minus4 = 2^31 (an SPS, then a slice that reads it)
	w := &bitWriter{}
	w.bits(0x67, 8)
	w.bits(66, 8)
	w.bits(0, 16)
	ue := func(v uint64) {
		n := 0
		for (v+1)>>uint(n+1) != 0 {
			n++
		}
		w.bits(0, n)
		w.bits(uint32(1), 1)
		w.bits(uint32((v+1)&(1<<uint(n)-1)), n)
	}
	ue(0)       // sps id
	ue(1 << 31) // log2_max_frame_num_minus4
	w.bit(1)
	w.alignZero()
	wide := append([]byte{0, 0, 0, 1}, escape(w.b)...)
	for name, au := range map[string][]byte{"huge picture": huge, "huge frame_num": wide} {
		start := time.Now()
		if _, err := NewConverter().Convert(au); err == nil {
			t.Errorf("%s: no error", name)
		}
		if d := time.Since(start); d > 100*time.Millisecond {
			t.Errorf("%s: took %v", name, d)
		}
	}
}
