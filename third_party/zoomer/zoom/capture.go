package zoom

import (
	"encoding/hex"
	"encoding/json"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
	"log"
	"os"
	"sync"
	"time"
)

// CaptureEnvVar names the environment variable that, when set to a file path,
// makes zoomer write a JSONL capture of everything needed to replay a session
// offline (raw media websocket frames, meeting key, roster nonces, and our own
// decrypted audio). The capture is consumed by tools/wasmref to check our
// decoder against Zoom's own WASM audio engine.
//
// The capture contains key material for the meeting; treat it as secret.
const CaptureEnvVar = "ZOOMER_CAPTURE"

type captureRecord struct {
	TMs    float64 `json:"t_ms"`
	Kind   string  `json:"kind"`
	Stream string  `json:"stream,omitempty"`
	Data   string  `json:"data,omitempty"`
	IV     string  `json:"iv,omitempty"`
	UserID int     `json:"user_id,omitempty"`
	ZoomID string  `json:"zoom_id,omitempty"`
	Meet   string  `json:"meeting_number,omitempty"`
	ConfID string  `json:"conf_id,omitempty"`
}

type capture struct {
	mu    sync.Mutex
	f     *os.File
	enc   *json.Encoder
	start time.Time
}

var (
	captureOnce sync.Once
	captureInst *capture
)

func getCapture() *capture {
	captureOnce.Do(func() {
		path := os.Getenv(CaptureEnvVar)
		if path == "" {
			return
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			log.Printf("capture: cannot open %v: %v", path, err)
			return
		}
		log.Printf("capture: writing session capture to %v", path)
		captureInst = &capture{f: f, enc: json.NewEncoder(f), start: time.Now()}
		rtp.AudioPlaintextHook = func(iv, plaintext []byte) {
			captureInst.write(captureRecord{Kind: "ours_plain", Stream: "a", IV: hex.EncodeToString(iv), Data: hex.EncodeToString(plaintext)})
		}
	})
	return captureInst
}

func (c *capture) write(rec captureRecord) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rec.TMs = float64(time.Since(c.start).Microseconds()) / 1000.0
	if err := c.enc.Encode(rec); err != nil {
		log.Printf("capture: write failed: %v", err)
	}
}

func captureSession(session *ZoomSession) {
	if session.JoinInfo == nil {
		return
	}
	getCapture().write(captureRecord{
		Kind:   "session",
		UserID: session.JoinInfo.UserID,
		ZoomID: session.JoinInfo.ZoomID,
		Meet:   session.MeetingNumber,
		ConfID: session.JoinInfo.ConID,
	})
}

func captureFrame(stream string, frame []byte) {
	c := getCapture()
	if c == nil {
		return
	}
	c.write(captureRecord{Kind: "ws", Stream: stream, Data: hex.EncodeToString(frame)})
}

// captureSent records a message we sent on a media websocket (e.g. a keyframe request).
func captureSent(stream string, frame []byte) {
	c := getCapture()
	if c == nil {
		return
	}
	c.write(captureRecord{Kind: "sent", Stream: stream, Data: hex.EncodeToString(frame)})
}

func captureMeetingKey(key []byte) {
	getCapture().write(captureRecord{Kind: "meeting_key", Data: hex.EncodeToString(key)})
}

func captureParticipant(userID int, secretNonce []byte) {
	getCapture().write(captureRecord{Kind: "participant", UserID: userID, Data: hex.EncodeToString(secretNonce)})
}
