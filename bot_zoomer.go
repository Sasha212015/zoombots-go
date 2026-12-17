package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/google/uuid"
)

func zoomSDKCreds() (key, secret string, ok bool) {
	key = strings.TrimSpace(os.Getenv("ZOOM_API_KEY"))
	secret = strings.TrimSpace(os.Getenv("ZOOM_API_SECRET"))
	return key, secret, key != "" && secret != ""
}

// runBotZoomer joins via Meeting SDK websocket protocol (no browser).
// Stays until ctx cancelled or session ends.
func runBotZoomer(ctx context.Context, id int, meetingURL, prefix string, fake bool) string {
	apiKey, apiSecret, ok := zoomSDKCreds()
	if !ok {
		fmt.Println("[bot]", id, "ZOOM_API_KEY / ZOOM_API_SECRET not set")
		return "error"
	}

	info, err := zoom.ParseZoomMeetingUrl(meetingURL)
	if err != nil {
		// fallback: maybe already "number?pwd=..." or plain number
		info, err = parseMeetingLoose(meetingURL)
		if err != nil {
			fmt.Println("[bot]", id, "parse url:", err)
			return "error"
		}
	}
	if info.MeetingPassword == "" {
		// library requires non-empty; some meetings have no passcode
		info.MeetingPassword = " "
	}

	name := nextDisplayName(id, prefix, fake)
	hwid := uuid.New().String()

	session, err := zoom.NewZoomSession(
		info.MeetingNumber,
		info.MeetingPassword,
		name,
		hwid,
		"",
		zoom.ZOOM_SDK_API_TYPE,
		apiKey,
		apiSecret,
	)
	if err != nil {
		fmt.Println("[bot]", id, "session:", err)
		return "error"
	}

	fmt.Println("[bot]", id, "joining as", name, "mn=", info.MeetingNumber)

	done := make(chan string, 1)
	go func() {
		err := session.MakeWebsocketConnection(func(s *zoom.ZoomSession, message zoom.Message) error {
			switch message.(type) {
			case *zoom.JoinConferenceResponse:
				// joined — soft presence
				_ = s.JoinAudioVoipChannel(true)
				_ = s.SetAudioMuted(true)
				_ = s.SetVideoMuted(true)
			case *zoom.ConferenceHoldChangeIndication:
				// waiting room etc. — stay connected
			}
			return nil
		})
		if err != nil {
			fmt.Println("[bot]", id, "ws end:", err)
			done <- "error"
			return
		}
		done <- "ended"
	}()

	select {
	case <-ctx.Done():
		fmt.Println("[bot]", id, "stopped")
		return "stopped"
	case res := <-done:
		return res
	case <-time.After(12 * time.Hour):
		return "ended"
	}
}

func parseMeetingLoose(raw string) (*zoom.ZoomMeetingInfo, error) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "zoom") || strings.Contains(raw, "/") {
		return zoom.ParseZoomMeetingUrl(raw)
	}
	// "123456789" or "123456789:pwd"
	if i := strings.IndexAny(raw, ": "); i > 0 {
		return &zoom.ZoomMeetingInfo{
			MeetingNumber:   strings.TrimSpace(raw[:i]),
			MeetingPassword: strings.TrimSpace(raw[i+1:]),
		}, nil
	}
	return &zoom.ZoomMeetingInfo{MeetingNumber: raw, MeetingPassword: " "}, nil
}
