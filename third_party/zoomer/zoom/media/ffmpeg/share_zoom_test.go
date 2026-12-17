package ffmpeg

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
)

// screen: a white page with lines of dark "text" and a moving coloured block.
func screen(w, h, k int) *media.VideoFrame {
	f := &media.VideoFrame{Width: w, Height: h, Y: make([]byte, w*h), U: make([]byte, w*h/4), V: make([]byte, w*h/4), PTS: time.Duration(k) * 200 * time.Millisecond}
	for i := range f.Y {
		f.Y[i] = 235
	}
	for i := range f.U {
		f.U[i], f.V[i] = 128, 128
	}
	for line := 0; line < h/24; line++ {
		y0 := 12 + line*24
		for x := 20; x < w-40-(line*37)%300; x++ {
			if (x/7)%5 == 4 {
				continue
			}
			for y := y0; y < y0+10 && y < h; y++ {
				f.Y[y*w+x] = 30
			}
		}
	}
	for y := 100; y < 140; y++ {
		for x := 100 + 20*k; x < 140+20*k && x < w; x++ {
			f.Y[y*w+x] = 81
			f.U[(y/2)*(w/2)+x/2], f.V[(y/2)*(w/2)+x/2] = 90, 240
		}
	}
	return f
}

// WASMREF_SHARE_GEN=out.jsonl writes what zoomer's share sender sends for a
// synthetic screen (NewH264Encoder + rtp.SharePacketizer, share_synth.mjs's
// synthetic keys) as a capture, plus out.jsonl.h264 (the stream) and
// out.jsonl.src.yuv. Zoom's share decoder renders it bit-exactly like any
// H.264 decoder:
//
//	node tools/wasmref/share_replay.mjs out.jsonl /tmp/zoom   # zoom_share.yuv
//	ffmpeg -i out.jsonl.h264 -f rawvideo -pix_fmt yuv420p std.yuv
func TestShareStreamForZoom(t *testing.T) {
	out := os.Getenv("WASMREF_SHARE_GEN")
	if out == "" {
		t.Skip("set WASMREF_SHARE_GEN to write a share capture for tools/wasmref/share_replay.mjs")
	}
	key, _ := hex.DecodeString("65fbae8adf1d0f9981552ad9eb45df4abb8af7c5ae1f1ba07ded223a2213f0a0") // sha256("zoomer synthetic share meeting key")
	nonce := []byte("zoomer-synth-sn!")
	sender := 16778240
	p, err := rtp.NewSharePacketizer(uint32(sender), key, nonce)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.Encode(map[string]interface{}{"t_ms": 0, "kind": "session", "user_id": 16779264, "zoom_id": "", "meeting_number": "0", "conf_id": "synthetic"})
	enc.Encode(map[string]interface{}{"t_ms": 0, "kind": "meeting_key", "data": hex.EncodeToString(key)})
	enc.Encode(map[string]interface{}{"t_ms": 0, "kind": "participant", "user_id": sender, "data": hex.EncodeToString(nonce)})
	raw, _ := os.Create(out + ".h264")
	defer raw.Close()
	src, _ := os.Create(out + ".src.yuv")
	defer src.Close()
	cur, base := uint16(0), uint16(0)
	h264 := NewH264Encoder(media.PacketFunc(func(pk *media.Packet) error {
		raw.Write(pk.Data)
		prev := cur
		cur += 5
		if pk.Keyframe {
			base, prev = cur, cur
		}
		msgs, err := p.Packetize(pk.Data, rtp.ShareFrameMeta{Timestamp: 1000 + uint32(pk.PTS/time.Millisecond)*90, Key: pk.Keyframe,
			Current: cur, Previous: prev, Base: base, Width: uint16(pk.Width), Height: uint16(pk.Height), Session: 1})
		for _, m := range msgs {
			enc.Encode(map[string]interface{}{"t_ms": float64(pk.PTS / time.Millisecond), "kind": "ws", "stream": "s", "data": hex.EncodeToString(m)})
		}
		return err
	}), H264Options{FPS: 5, Bitrate: 1500000})
	for k := 0; k < 15; k++ {
		fr := screen(1280, 720, k)
		src.Write(append(append(append([]byte{}, fr.Y...), fr.U...), fr.V...))
		if err := h264.WriteVideo(fr); err != nil {
			t.Fatal(err)
		}
	}
	if err := h264.Close(); err != nil {
		t.Fatal(err)
	}
}
