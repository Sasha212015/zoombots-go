package zoom

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io/ioutil"
	"os"
	"testing"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
)

// TestVideoFramesFromCapture runs a video session capture through our decoder:
// frames must come out in timestamp order, each once. With WASMREF_VIDEO_OUT
// set it writes the H.264 stream, which tools/wasmref/video_replay.mjs checks
// against Zoom's own decoder:
//
//	WASMREF_VIDEO_CAPTURE=/tmp/session-video.jsonl WASMREF_VIDEO_OUT=/tmp/ours.h264 \
//	  go test -tags nolibopusfile ./zoom -run VideoFramesFromCapture -v
//	node tools/wasmref/video_replay.mjs /tmp/session-video.jsonl /tmp/out /tmp/ours.h264
func TestVideoFramesFromCapture(t *testing.T) {
	capturePath := os.Getenv("WASMREF_VIDEO_CAPTURE")
	if capturePath == "" {
		t.Skip("set WASMREF_VIDEO_CAPTURE to decode a video capture")
	}
	// Same offset as StartReceiveChannel: 0x67 frames carry RTP at 28.
	reqs := decodeCaptureFrames(t, capturePath, rtp.STREAM_TYPE_VIDEO, "v", RTP_VIDEO_PKT, 28, os.Getenv("WASMREF_VIDEO_OUT"))
	t.Logf("keyframe requests: %d", len(reqs))
	// WASMREF_VIDEO_ZOOM_SENT: zoom_video_sent.jsonl from tools/wasmref/video_replay.mjs
	// on the same capture (which must lack keyframes for Zoom to ask).
	if sentPath := os.Getenv("WASMREF_VIDEO_ZOOM_SENT"); sentPath != "" {
		var zoomReqs [][]byte
		for _, l := range readLines(t, sentPath) {
			var r struct{ Data string }
			if json.Unmarshal([]byte(l), &r) == nil {
				if b, _ := hex.DecodeString(r.Data); len(b) > 0 && b[0] == 0x11 {
					zoomReqs = append(zoomReqs, b)
				}
			}
		}
		compareKeyframeRequests(t, reqs, zoomReqs)
	}
}

// compareKeyframeRequests checks our first keyframe request against Zoom's
// (bytes 1-3 aside, Zoom leaves them unset). Later ones depend on timing,
// so they're only logged.
func compareKeyframeRequests(t *testing.T, reqs []captureRequest, zoomReqs [][]byte) {
	t.Helper()
	t.Logf("Zoom sent %d keyframe requests", len(zoomReqs))
	if len(zoomReqs) == 0 || len(reqs) == 0 {
		t.Fatalf("keyframe requests: ours %d, Zoom's %d", len(reqs), len(zoomReqs))
	}
	mask := func(b []byte) string {
		c := append([]byte{}, b...)
		c[1], c[2], c[3] = 0, 0, 0
		return hex.EncodeToString(c)
	}
	if mask(reqs[0].data) != mask(zoomReqs[0]) {
		t.Errorf("first keyframe request %s, Zoom's %s", mask(reqs[0].data), mask(zoomReqs[0]))
	}
	for i := 0; i < len(zoomReqs) && i < 6; i++ {
		ours := "-"
		if i < len(reqs) {
			ours = mask(reqs[i].data)
		}
		t.Logf("request %d: ours %s Zoom %s", i, ours, mask(zoomReqs[i]))
	}
}

// TestScreenShareFramesFromCapture does the same for screen share (0x4D
// frames, RTP at offset 4). tools/wasmref/share_synth.mjs makes such a capture
// with Zoom's own encoder, and share_replay.mjs checks our output against
// Zoom's decoder:
//
//	node tools/wasmref/share_synth.mjs /tmp/share.jsonl
//	WASMREF_SHARE_CAPTURE=/tmp/share.jsonl WASMREF_SHARE_OUT=/tmp/share.h264 \
//	  go test -tags nolibopusfile ./zoom -run ScreenShareFramesFromCapture -v
//	node tools/wasmref/share_replay.mjs /tmp/share.jsonl /tmp/out /tmp/share.h264
func TestScreenShareFramesFromCapture(t *testing.T) {
	capturePath := os.Getenv("WASMREF_SHARE_CAPTURE")
	if capturePath == "" {
		t.Skip("set WASMREF_SHARE_CAPTURE to decode a screen-share capture")
	}
	reqs := decodeCaptureFrames(t, capturePath, rtp.STREAM_TYPE_SCREENSHARE, "s", RTP_SCREENSHARE_PKT, 4, os.Getenv("WASMREF_SHARE_OUT"))
	for i, r := range reqs {
		if i < 5 {
			t.Logf("keyframe request at %.0f ms: %x", r.tMs, r.data)
		}
	}
	t.Logf("keyframe requests: %d", len(reqs))
	// WASMREF_SHARE_ZOOM_SENT: zoom_share_sent.jsonl from tools/wasmref/share_replay.mjs
	// on the same capture. Our first request must equal Zoom's (bytes 1-3 aside,
	// Zoom leaves them unset). Later ones depend on timing, so they're only logged.
	if sentPath := os.Getenv("WASMREF_SHARE_ZOOM_SENT"); sentPath != "" {
		var zoomReqs [][]byte
		for _, l := range readLines(t, sentPath) {
			var r struct{ Cmd, Data string }
			if json.Unmarshal([]byte(l), &r) == nil && r.Cmd == "Send_Data" {
				b, _ := hex.DecodeString(r.Data)
				if len(b) > 0 && b[0] == 0x21 {
					zoomReqs = append(zoomReqs, b)
				}
			}
		}
		compareKeyframeRequests(t, reqs, zoomReqs)
	}
}

type captureRequest struct {
	tMs  float64
	data []byte
}

// decodeCaptureFrames feeds the capture's ws frames of one stream through our
// decoder and checks frames come out in timestamp order, each once (a
// restarted screen share starts a new timeline). With
// outPath set it writes the H.264 stream.
// It returns the keyframe requests the decoder asked for, on the capture's clock.
func decodeCaptureFrames(t *testing.T, capturePath string, streamType rtp.StreamType, stream string, pktType byte, offset int, outPath string) []captureRequest {
	d := rtp.NewZoomRtpDecoder(streamType)
	var out []byte
	var lastTs uint32
	frames, decodeErrs := 0, 0
	seen := map[uint32][16]byte{}
	var reqs []captureRequest
	for _, l := range readLines(t, capturePath) {
		var r struct {
			Kind, Stream, Data string
			UserID             int     `json:"user_id"`
			TMs                float64 `json:"t_ms"`
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		b, _ := hex.DecodeString(r.Data)
		switch {
		case r.Kind == "meeting_key":
			d.ParticipantRoster.SetSharedMeetingKey(b)
		case r.Kind == "participant":
			d.ParticipantRoster.AddParticipant(r.UserID, b)
		case r.Kind == "ws" && r.Stream == stream && len(b) > offset && b[0] == pktType:
			samples, err := d.Decode(b[offset:])
			if err != nil {
				decodeErrs++
				continue
			}
			for _, s := range samples {
				// A restarted screen share jumps back by more than VideoRestartJump.
				restart := frames > 0 && int32(lastTs-s.PacketTimestamp) > rtp.VideoRestartJump
				if restart {
					t.Logf("stream restart: ts %d -> %d", lastTs, s.PacketTimestamp)
					seen = map[uint32][16]byte{}
				} else if frames > 0 && int32(s.PacketTimestamp-lastTs) <= 0 {
					t.Errorf("frame ts %d not after %d", s.PacketTimestamp, lastTs)
				}
				if _, dup := seen[s.PacketTimestamp]; dup {
					t.Errorf("frame ts %d emitted twice", s.PacketTimestamp)
				}
				seen[s.PacketTimestamp] = md5.Sum(s.Data)
				lastTs = s.PacketTimestamp
				frames++
				out = append(out, s.Data...)
			}
			now := time.Unix(0, 0).Add(time.Duration(r.TMs * float64(time.Millisecond)))
			for _, req := range d.KeyframeRequests(now) {
				reqs = append(reqs, captureRequest{r.TMs, req})
			}
		}
	}
	t.Logf("frames=%d decodeErrors=%d", frames, decodeErrs)
	if frames == 0 {
		t.Fatal("no frames decoded")
	}
	if outPath != "" {
		if err := ioutil.WriteFile(outPath, out, 0644); err != nil {
			t.Fatal(err)
		}
	}
	return reqs
}
