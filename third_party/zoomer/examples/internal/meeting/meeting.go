// Package meeting has the parts the examples share: joining a meeting,
// keeping several streams' keys and participants current, and stopping
// cleanly on Ctrl-C.
package meeting

import (
	"io"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/joho/godotenv"
)

// LogToFile logs to stdout and a timestamped .log file.
func LogToFile() {
	f, err := os.OpenFile(time.Now().Format("2006-01-02-15-04-05")+".log", os.O_RDWR|os.O_CREATE|os.O_APPEND, 0666)
	if err != nil {
		log.Fatalf("error opening log file: %v", err)
	}
	log.SetOutput(io.MultiWriter(os.Stdout, f))
}

// NewSession creates a session for meetingURL with the credentials in .env
// (ZOOM_API_KEY, ZOOM_API_SECRET, ZOOM_NAME, ZOOM_HWID).
func NewSession(meetingURL string) (*zoom.ZoomSession, error) {
	info, err := zoom.ParseZoomMeetingUrl(meetingURL)
	if err != nil {
		return nil, err
	}
	if err := godotenv.Load(); err != nil {
		return nil, err
	}
	apiType := zoom.ZOOM_SDK_API_TYPE
	if os.Getenv("ZOOM_API_KEY") == "jwt" {
		apiType = zoom.ZOOM_JWT_API_TYPE
	}
	return zoom.NewZoomSession(info.MeetingNumber, info.MeetingPassword, os.Getenv("ZOOM_NAME"), os.Getenv("ZOOM_HWID"), "", apiType, os.Getenv("ZOOM_API_KEY"), os.Getenv("ZOOM_API_SECRET"))
}

// Streams tracks the streams of a session and gives each the meeting key
// and participants it needs to decrypt, including ones that arrived before
// the stream was created.
type Streams struct {
	mu           sync.Mutex
	all          []*zoom.ZoomStreams
	key          string
	participants map[int]string
}

// Add starts tracking s.
func (t *Streams) Add(s *zoom.ZoomStreams) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.all = append(t.all, s)
	if t.key != "" {
		s.SetSharedMeetingKey(t.key)
	}
	for id, zoomID := range t.participants {
		s.AddParticipant(id, zoomID)
	}
}

// SetKey sets the meeting (sharing) key on all streams.
func (t *Streams) SetKey(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.key = key
	for _, s := range t.all {
		if err := s.SetSharedMeetingKey(key); err != nil {
			log.Printf("meeting key: %v", err)
		}
	}
}

// AddParticipant adds a participant to all streams.
func (t *Streams) AddParticipant(id int, zoomID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.participants == nil {
		t.participants = map[int]string{}
	}
	t.participants[id] = zoomID
	for _, s := range t.all {
		s.AddParticipant(id, zoomID)
	}
}

// Close stops all streams (waiting for their last packets).
func (t *Streams) Close() {
	t.mu.Lock()
	all := t.all
	t.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
}

// JoinAudio joins the meeting's audio, which is needed to receive it.
func JoinAudio(session *zoom.ZoomSession) error {
	if err := session.SignalAudioStatus(0, 1); err != nil {
		return err
	}
	if err := session.JoinAudioVoipChannel(true); err != nil {
		return err
	}
	return session.SignalAudioStatus(1, 2)
}

// OnInterrupt runs stop on Ctrl-C (or SIGTERM) and exits.
func OnInterrupt(stop func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-c
		log.Printf("stopping")
		stop()
		os.Exit(0)
	}()
}
