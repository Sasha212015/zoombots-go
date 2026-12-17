package ffmpeg

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"io"
	"io/ioutil"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// splitAccessUnits splits an Annex B stream as zoomer writes it (one slice
// per picture, SPS/PPS in front of keyframes) into access units.
func splitAccessUnits(stream []byte) [][]byte {
	var starts []int
	for i := 0; i+3 < len(stream); i++ {
		if stream[i] == 0 && stream[i+1] == 0 && stream[i+2] == 1 {
			s := i
			if s > 0 && stream[s-1] == 0 {
				s--
			}
			starts = append(starts, s)
			i += 2
		}
	}
	var aus [][]byte
	auStart, haveSlice := -1, false
	for _, s := range starts {
		hdr := s + 3
		if stream[s+2] == 0 {
			hdr++
		}
		t := stream[hdr] & 31
		newAU := false
		switch {
		case t == 6 || t == 7 || t == 8 || t == 9:
			newAU = haveSlice
		case t == 1 || t == 5:
			newAU = haveSlice && stream[hdr+1]&0x80 != 0 // first_mb_in_slice == 0
		}
		if newAU {
			aus = append(aus, stream[auStart:s])
			auStart, haveSlice = s, false
		}
		if auStart < 0 {
			auStart = s
		}
		if t == 1 || t == 5 {
			haveSlice = true
		}
	}
	if auStart >= 0 {
		aus = append(aus, stream[auStart:])
	}
	return aus
}

func hasIDR(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 && au[i+3]&31 == 5 {
			return true
		}
	}
	return false
}

func packets(t *testing.T, path string, codec media.Codec, kind media.Kind) []*media.Packet {
	stream, err := ioutil.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []*media.Packet
	for i, au := range splitAccessUnits(stream) {
		out = append(out, &media.Packet{Source: media.Source{Kind: kind, SSRC: 0x01000403, UserID: 0x01000400},
			Codec: codec, Data: au, PTS: time.Duration(i) * 200 * time.Millisecond, Keyframe: hasIDR(au)})
	}
	return out
}

func decodeAll(t *testing.T, pkts []*media.Packet) []*media.VideoFrame {
	var frames []*media.VideoFrame
	dec := NewDecoder(media.VideoFunc(func(f *media.VideoFrame) error { frames = append(frames, f); return nil }), nil)
	for _, p := range pkts {
		if err := dec.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := dec.Close(); err != nil {
		t.Fatal(err)
	}
	return frames
}

func i420(f *media.VideoFrame) []byte {
	return append(append(append([]byte{}, f.Y...), f.U...), f.V...)
}

// testdata/text.h264: a synthetic screen (text) encoded by Zoom's own encoder
// (tools/wasmref/share_synth.mjs): a keyframe with Zoom screen-content
// macroblocks, then a P frame. Zoom's decoder (tools/wasmref/share_replay.mjs)
// renders only the second; its md5 is below.
func TestDecodeShareMatchesZoom(t *testing.T) {
	frames := decodeAll(t, packets(t, "testdata/text.h264", media.ZoomShare, media.Share))
	if len(frames) != 2 {
		t.Fatalf("%d frames, want 2", len(frames))
	}
	f := frames[1]
	if f.Width != 320 || f.Height != 192 || f.Kind != media.Share || f.UserID != 0x01000400 {
		t.Fatalf("frame %dx%d %v", f.Width, f.Height, f.Source)
	}
	if f.PTS != 200*time.Millisecond {
		t.Fatalf("PTS %v, want the packet's 200ms", f.PTS)
	}
	sum := md5.Sum(i420(f))
	if got, want := hex.EncodeToString(sum[:]), "d62b30564c8c309b492ac5875a51121b"; got != want {
		t.Fatalf("frame 1 md5 %s, want Zoom's %s", got, want)
	}
}

// The same stream as plain H.264 (camera video): the decoder must not read
// Zoom's screen-content flag there, so the picture differs.
func TestDecodeH264WithoutScreenContent(t *testing.T) {
	frames := decodeAll(t, packets(t, "testdata/text.h264", media.H264, media.Video))
	for _, f := range frames {
		sum := md5.Sum(i420(f))
		if hex.EncodeToString(sum[:]) == "d62b30564c8c309b492ac5875a51121b" {
			t.Fatal("decoded screen-content macroblocks in a plain H.264 stream")
		}
	}
}

// oggPackets returns the Opus packets of an Ogg file (header packets left out).
func oggPackets(t *testing.T, path string) [][]byte {
	b, err := ioutil.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pkts [][]byte
	var cur []byte
	for len(b) >= 27 && string(b[:4]) == "OggS" {
		nseg := int(b[26])
		lacing := b[27 : 27+nseg]
		data := b[27+nseg:]
		off := 0
		for _, l := range lacing {
			cur = append(cur, data[off:off+int(l)]...)
			off += int(l)
			if l < 255 {
				pkts = append(pkts, cur)
				cur = nil
			}
		}
		b = data[off:]
	}
	return pkts[2:] // OpusHead, OpusTags
}

func TestDecodeOpus(t *testing.T) {
	var pcm []int16
	var pts []time.Duration
	dec := NewDecoder(nil, media.AudioFunc(func(f *media.AudioFrame) error {
		if f.SampleRate != 48000 || f.Channels != 1 {
			t.Fatalf("format %d Hz %d ch", f.SampleRate, f.Channels)
		}
		pcm = append(pcm, f.PCM...)
		pts = append(pts, f.PTS)
		return nil
	}))
	for i, data := range oggPackets(t, "testdata/tone.opus") {
		p := &media.Packet{Source: media.Source{Kind: media.Audio, SSRC: 0x01000401}, Codec: media.Opus, Data: data, PTS: time.Duration(i) * 20 * time.Millisecond}
		if err := dec.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := dec.Close(); err != nil {
		t.Fatal(err)
	}
	if len(pcm) < 40000 {
		t.Fatalf("%d samples, want ~1 s", len(pcm))
	}
	if pts[1]-pts[0] != 20*time.Millisecond {
		t.Fatalf("PTS %v", pts[:3])
	}
	// The tone: energy at 440 Hz (Goertzel), little elsewhere.
	power := func(freq float64) float64 {
		k := 2 * math.Cos(2*math.Pi*freq/48000)
		var s1, s2 float64
		for _, v := range pcm[4800:43200] {
			s := float64(v) + k*s1 - s2
			s2, s1 = s1, s
		}
		return s1*s1 + s2*s2 - k*s1*s2
	}
	if p440, p1000 := power(440), power(1000); p440 < 1000*p1000 {
		t.Fatalf("no 440 Hz tone: %g vs %g at 1 kHz", p440, p1000)
	}
}

// MP4 with screen share and audio (as from a media.Mixer).
func TestMP4VideoAndAudio(t *testing.T) {
	dir, err := ioutil.TempDir("", "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "out.mp4")
	mp4 := NewMP4(path, MP4Options{})
	dec := NewDecoder(mp4, mp4)
	// Audio first: held back until the first picture sets the video size.
	tone := make([]int16, 960)
	for i := range tone {
		tone[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/48000))
	}
	for i := 0; i < 50; i++ {
		if err := mp4.WriteAudio(&media.AudioFrame{PTS: time.Duration(i) * 20 * time.Millisecond, SampleRate: 48000, Channels: 1, PCM: tone}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range packets(t, "testdata/text.h264", media.ZoomShare, media.Share) {
		p.PTS += 100 * time.Millisecond
		if err := dec.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := dec.Close(); err != nil { // closes mp4 too
		t.Fatal(err)
	}
	b, err := ioutil.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ftyp", "avc1", "mp4a", "moof"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Fatalf("MP4 has no %q box (%d bytes)", want, len(b))
		}
	}
	if err := mp4.WriteAudio(&media.AudioFrame{SampleRate: 48000, Channels: 1, PCM: tone}); err != media.ErrClosed {
		t.Fatalf("write after close: %v", err)
	}
}

// With a real capture: ZOOMER_SHARE_H264 is a screen-share stream zoomer
// recorded (raw.H264File, or WASMREF_SHARE_OUT of the zoom package test),
// ZOOMER_SHARE_ZOOM_YUV the zoom_share.yuv that tools/wasmref/share_replay.mjs
// renders from the same capture. Every frame Zoom rendered must be among
// ours, bit-exact.
func TestCaptureMatchesZoom(t *testing.T) {
	h264, zoomYUV := os.Getenv("ZOOMER_SHARE_H264"), os.Getenv("ZOOMER_SHARE_ZOOM_YUV")
	if h264 == "" || zoomYUV == "" {
		t.Skip("set ZOOMER_SHARE_H264 and ZOOMER_SHARE_ZOOM_YUV")
	}
	ours := map[[16]byte]bool{}
	n := 0
	size := 0
	dec := NewDecoder(media.VideoFunc(func(f *media.VideoFrame) error {
		b := i420(f)
		size = len(b)
		ours[md5.Sum(b)] = true
		n++
		return nil
	}), nil)
	for _, p := range packets(t, h264, media.ZoomShare, media.Share) {
		if err := dec.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	dec.Close()
	if n == 0 {
		t.Fatal("no frames")
	}
	zf, err := os.Open(zoomYUV)
	if err != nil {
		t.Fatal(err)
	}
	defer zf.Close()
	buf := make([]byte, size)
	total, missing := 0, 0
	for {
		if _, err := io.ReadFull(zf, buf); err != nil {
			break
		}
		if !ours[md5.Sum(buf)] {
			missing++
			if missing <= 3 {
				t.Errorf("Zoom frame %d not in our output", total)
			}
		}
		total++
	}
	t.Logf("decoded %d frames; %d/%d of Zoom's frames bit-exact", n, total-missing, total)
	if total == 0 {
		t.Fatal("no Zoom frames of our size")
	}
}

func pattern(w, h, k int) *media.VideoFrame {
	f := &media.VideoFrame{Width: w, Height: h, Y: make([]byte, w*h), U: make([]byte, w*h/4), V: make([]byte, w*h/4), PTS: time.Duration(k) * time.Second / 15}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f.Y[y*w+x] = byte(x + y + 4*k)
		}
	}
	for i := range f.U {
		f.U[i], f.V[i] = byte(128+k), byte(128-k)
	}
	return f
}

// Encode (libopenh264 or libx264), decode back; keyframes when asked.
func TestH264EncoderRoundTrip(t *testing.T) {
	var pkts []*media.Packet
	enc := NewH264Encoder(media.PacketFunc(func(p *media.Packet) error { pkts = append(pkts, p); return nil }), H264Options{FPS: 15, KeyframeInterval: 10 * time.Second})
	for k := 0; k < 30; k++ {
		if k == 20 {
			enc.RequestKeyframe()
		}
		if err := enc.WriteVideo(pattern(320, 180, k)); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if len(pkts) != 30 || !pkts[0].Keyframe || !pkts[20].Keyframe || pkts[10].Keyframe || pkts[0].Codec != media.H264 {
		t.Fatalf("%d packets, keyframes at 0:%v 10:%v 20:%v", len(pkts), pkts[0].Keyframe, pkts[10].Keyframe, pkts[20].Keyframe)
	}
	if pkts[5].PTS != pattern(320, 180, 5).PTS {
		t.Fatalf("PTS %v", pkts[5].PTS)
	}
	var frames []*media.VideoFrame
	dec := NewDecoder(media.VideoFunc(func(f *media.VideoFrame) error { frames = append(frames, f); return nil }), nil)
	for _, p := range pkts {
		p.SSRC = 2
		if err := dec.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	dec.Close()
	if len(frames) != 30 || frames[0].Width != 320 || frames[0].Height != 180 {
		t.Fatalf("decoded %d frames", len(frames))
	}
	// lossy, but close: mean absolute error of the luma
	var sum int
	for i, v := range frames[15].Y {
		d := int(v) - int(pattern(320, 180, 15).Y[i])
		if d < 0 {
			d = -d
		}
		sum += d
	}
	if mae := float64(sum) / float64(len(frames[15].Y)); mae > 12 {
		t.Fatalf("decoded picture too far off: mean error %.1f", mae)
	}
}
