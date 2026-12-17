package zoom

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
	"github.com/RealKeyboardWarrior/zoomer/zoom/streampkt"
)

// TestAudioDecryptAgainstZoomReference replays a session capture (ZOOMER_CAPTURE)
// through our audio decoder and checks every decrypted payload against the
// decrypted RTP that Zoom's own audio wasm pipes out (tools/wasmref/replay.mjs).
//
//	WASMREF_CAPTURE=/tmp/session.jsonl WASMREF_PIPE=out/zoom_pipe.jsonl \
//	  [WASMREF_OUT=/tmp/session.ours.jsonl] go test ./zoom -run ZoomReference -v
//
// WASMREF_OUT writes the capture plus our ours_plain records, so replay.mjs can
// also compare our Opus-decoded PCM against Zoom's.
func TestAudioDecryptAgainstZoomReference(t *testing.T) {
	capturePath, pipePath := os.Getenv("WASMREF_CAPTURE"), os.Getenv("WASMREF_PIPE")
	if capturePath == "" || pipePath == "" {
		t.Skip("set WASMREF_CAPTURE and WASMREF_PIPE to run against a Zoom reference")
	}

	type rec struct {
		Kind   string `json:"kind"`
		Stream string `json:"stream"`
		Data   string `json:"data"`
		UserID int    `json:"user_id"`
	}
	lines := readLines(t, capturePath)
	decoder := rtp.NewZoomRtpDecoder(rtp.STREAM_TYPE_AUDIO)
	var frames [][]byte
	for _, l := range lines {
		var r rec
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		data, _ := hex.DecodeString(r.Data)
		switch {
		case r.Kind == "meeting_key":
			decoder.ParticipantRoster.SetSharedMeetingKey(data)
		case r.Kind == "participant":
			decoder.ParticipantRoster.AddParticipant(r.UserID, data) // duplicates are fine
		case r.Kind == "ws" && r.Stream == "a" && len(data) > 0 && data[0] == RTP_AUDIO_PKT:
			frames = append(frames, data)
		}
	}

	var pipe [][]byte
	for _, l := range readLines(t, pipePath) {
		var p struct{ Head, Data string }
		if err := json.Unmarshal([]byte(l), &p); err != nil {
			t.Fatal(err)
		}
		b, _ := hex.DecodeString(p.Head + p.Data)
		pipe = append(pipe, b)
	}

	type plain struct{ iv, data []byte }
	var ours []plain
	prev := rtp.AudioPlaintextHook
	rtp.AudioPlaintextHook = func(iv, p []byte) {
		ours = append(ours, plain{append([]byte(nil), iv...), append([]byte(nil), p...)})
	}
	defer func() { rtp.AudioPlaintextHook = prev }()

	decodeErrs := 0
	for _, f := range frames {
		pkt := &streampkt.ZoomAudioPkt{}
		if err := pkt.Unmarshal(f); err != nil {
			t.Fatal(err)
		}
		if _, err := decoder.Decode(pkt.Rtp); err != nil {
			decodeErrs++
		}
	}

	matched := 0
	for i, o := range ours {
		found := false
		for _, p := range pipe {
			if bytes.Contains(p, o.data) {
				found = true
				break
			}
		}
		if found {
			matched++
		} else if i < 3 {
			t.Logf("no Zoom match for iv=%x plaintext=%x", o.iv, o.data)
		}
	}
	t.Logf("frames=%d decodeErrors=%d decrypted=%d matchedZoom=%d", len(frames), decodeErrs, len(ours), matched)

	// The sample builder holds back up to its reorder window at the end of the capture.
	if len(ours) < len(frames)-rtp.AudioMaxLatePackets {
		t.Errorf("decrypted %d of %d audio frames", len(ours), len(frames))
	}
	if matched != len(ours) {
		t.Errorf("%d of %d decrypted payloads differ from Zoom's reference", len(ours)-matched, len(ours))
	}

	if out := os.Getenv("WASMREF_OUT"); out != "" {
		f, err := os.Create(out)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		w := bufio.NewWriter(f)
		for _, l := range lines {
			w.WriteString(l + "\n")
		}
		enc := json.NewEncoder(w)
		for _, o := range ours {
			enc.Encode(captureRecord{Kind: "ours_plain", Stream: "a", IV: hex.EncodeToString(o.iv), Data: hex.EncodeToString(o.data)})
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
	}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		if len(sc.Bytes()) > 0 {
			lines = append(lines, sc.Text())
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}
