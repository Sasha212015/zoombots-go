package zoom

import (
	"bufio"
	"encoding/json"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
	"os"
	"path/filepath"
	"testing"
)

func TestCaptureWritesReplayableRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capture.jsonl")
	os.Setenv(CaptureEnvVar, path)
	defer os.Unsetenv(CaptureEnvVar)

	captureMeetingKey([]byte{0xaa, 0xbb})
	captureParticipant(16778240, []byte{0x01})
	captureFrame("a", []byte{0x6b, 0x00})
	rtp.AudioPlaintextHook([]byte{0x18}, []byte{0xfc, 0xff})

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var kinds []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec captureRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, rec.Kind+":"+rec.Data)
	}
	want := []string{"meeting_key:aabb", "participant:01", "ws:6b00", "ours_plain:fcff"}
	if len(kinds) != len(want) {
		t.Fatalf("got %v want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("got %v want %v", kinds, want)
		}
	}
}
