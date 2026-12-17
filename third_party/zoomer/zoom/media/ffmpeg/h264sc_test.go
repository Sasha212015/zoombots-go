package ffmpeg

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
)

// Zoom share streams decode (through zoom/media/h264sc) to exactly the
// pictures of a screen-content decoder: ZOOMER_SHARE_STREAMS lists
// stream.h264=reference.yuv pairs (comma separated), the stream as
// raw.H264File writes it, the reference I420 frames from Zoom's decoder
// (tools/wasmref/share_replay.mjs) or the patched FFmpeg of
// tools/ffmpeg-zoom (ffmpeg -zoom_screen_content 1 -i stream.h264 -f
// rawvideo ref.yuv). testdata/text.h264 is checked against Zoom's picture
// in TestDecodeShareMatchesZoom.
func TestShareStreamsMatchReference(t *testing.T) {
	pairs := os.Getenv("ZOOMER_SHARE_STREAMS")
	if pairs == "" {
		t.Skip("set ZOOMER_SHARE_STREAMS to stream.h264=reference.yuv pairs")
	}
	for _, pair := range strings.Split(pairs, ",") {
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) != 2 {
			t.Fatalf("%q: want stream.h264=reference.yuv", pair)
		}
		t.Run(kv[0], func(t *testing.T) {
			frames := decodeAll(t, packets(t, kv[0], media.ZoomShare, media.Share))
			ref, err := os.Open(kv[1])
			if err != nil {
				t.Fatal(err)
			}
			defer ref.Close()
			for i, f := range frames {
				got := i420(f)
				want := make([]byte, len(got))
				if _, err := io.ReadFull(ref, want); err != nil {
					t.Fatalf("reference ends at frame %d of %d", i, len(frames))
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("frame %d differs (%dx%d)", i, f.Width, f.Height)
				}
			}
			if n, _ := ref.Read(make([]byte, 1)); n != 0 {
				t.Fatalf("reference has more than our %d frames", len(frames))
			}
			t.Logf("%d frames bit-exact, %s", len(frames), dims(frames))
		})
	}
}

func dims(frames []*media.VideoFrame) string {
	if len(frames) == 0 {
		return "none"
	}
	return fmt.Sprintf("%dx%d", frames[0].Width, frames[0].Height)
}
