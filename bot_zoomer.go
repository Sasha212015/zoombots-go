package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/ffmpeg"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/libopus"
	"github.com/google/uuid"
)

func zoomSDKCreds() (key, secret string, ok bool) {
	key = strings.TrimSpace(os.Getenv("ZOOM_API_KEY"))
	secret = strings.TrimSpace(os.Getenv("ZOOM_API_SECRET"))
	return key, secret, key != "" && secret != ""
}

// runBotZoomer joins via Meeting SDK websocket protocol (no browser).
// Stays until ctx cancelled or session ends.
func runBotZoomer(ctx context.Context, id int, meetingURL, camPath, wavPath, prefix string, fake bool) string {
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
	var video, audio *zoom.ZoomStreams
	mediaStop := make(chan struct{})
	defer func() {
		close(mediaStop)
		if video != nil {
			video.Close()
		}
		if audio != nil {
			audio.Close()
		}
	}()
	var mediaStarted bool
	go func() {
		err := session.MakeWebsocketConnection(func(s *zoom.ZoomSession, message zoom.Message) error {
			switch m := message.(type) {
			case *zoom.JoinConferenceResponse:
				var err error
				video, err = zoom.CreateZoomVideoStreams(s, media.PacketFunc(func(*media.Packet) error { return nil }))
				if err != nil {
					return err
				}
				audio, err = zoom.CreateZoomAudioStreams(s, media.PacketFunc(func(*media.Packet) error { return nil }))
				if err != nil {
					video.Close()
					return err
				}
			case *zoom.ConferenceHoldChangeIndication:
				// waiting room etc. — stay connected
			case *zoom.SharingEncryptKeyIndication:
				if video == nil || audio == nil {
					return nil
				}
				if err := video.SetSharedMeetingKey(m.EncryptKey); err != nil {
					return err
				}
				if err := audio.SetSharedMeetingKey(m.EncryptKey); err != nil {
					return err
				}
				if !mediaStarted {
					mediaStarted = true
					if err := s.JoinAudioVoipChannel(true); err != nil {
						return err
					}
					if err := s.SetAudioMuted(false); err != nil {
						return err
					}
					if err := s.SetVideoMuted(false); err != nil {
						return err
					}
					go sendZoomVideo(camPath, video, mediaStop)
					go sendZoomAudio(wavPath, audio, mediaStop)
				}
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

func sendZoomAudio(path string, streams *zoom.ZoomStreams, stop <-chan struct{}) {
	clip, err := media.ReadWAV(path)
	if err != nil {
		fmt.Println("[media] audio read:", err)
		return
	}
	clip = clip.Resample(48000)
	sender, err := streams.AudioSender()
	if err != nil {
		fmt.Println("[media] audio sender:", err)
		return
	}
	enc, err := libopus.NewEncoder(sender)
	if err != nil {
		fmt.Println("[media] opus encoder:", err)
		return
	}
	defer enc.Close()
	const chunk = libopus.FrameSamples
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		for i := 0; i+chunk <= clip.Samples(); i += chunk {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			f := &media.AudioFrame{PTS: time.Duration(i/chunk) * 20 * time.Millisecond, SampleRate: 48000, Channels: clip.Channels, PCM: clip.PCM[i*clip.Channels : (i+chunk)*clip.Channels]}
			if err := enc.WriteAudio(f); err != nil {
				fmt.Println("[media] audio send:", err)
				return
			}
		}
	}
}

func sendZoomVideo(path string, streams *zoom.ZoomStreams, stop <-chan struct{}) {
	sender, err := streams.VideoSender()
	if err != nil {
		fmt.Println("[media] video sender:", err)
		return
	}
	enc := ffmpeg.NewH264Encoder(sender, ffmpeg.H264Options{FPS: 10, Bitrate: 600000})
	sender.OnKeyframeRequest = enc.RequestKeyframe
	defer enc.Close()
	var frameNo int64
	for {
		cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-re", "-i", path, "-an", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-")
		out, err := cmd.StdoutPipe()
		if err != nil {
			fmt.Println("[media] video pipe:", err)
			return
		}
		if err := cmd.Start(); err != nil {
			fmt.Println("[media] ffmpeg:", err)
			return
		}
		const w, h = 480, 360
		ySize, cSize := w*h, w*h/4
		buf := make([]byte, ySize+2*cSize)
		for {
			select {
			case <-stop:
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return
			default:
			}
			if _, err := io.ReadFull(out, buf); err != nil {
				break
			}
			f := &media.VideoFrame{PTS: time.Duration(frameNo) * 100 * time.Millisecond, Width: w, Height: h, Y: buf[:ySize], U: buf[ySize : ySize+cSize], V: buf[ySize+cSize:]}
			frameNo++
			if err := enc.WriteVideo(f); err != nil {
				fmt.Println("[media] video send:", err)
				break
			}
		}
		_ = cmd.Wait()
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
