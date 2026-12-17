// Shows a moving test pattern as the bot's camera. Needs FFmpeg 9 (brew install ffmpeg pkgconf, or the
// distribution's libav*-dev packages), see zoom/media/ffmpeg.
//
//	go run -tags nolibopusfile ./examples/send-video -url '<meeting url>' [-size 640x360] [-fps 15] [-bitrate 800000]
package main

import (
	"flag"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/examples/internal/meeting"
	"github.com/RealKeyboardWarrior/zoomer/examples/internal/testpattern"
	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/ffmpeg"
)

func main() {
	meeting.LogToFile()
	meetingURL := flag.String("url", "", "Meeting URL")
	size := flag.String("size", "640x360", "picture size")
	fps := flag.Int("fps", 15, "frames per second")
	bitrate := flag.Int("bitrate", 0, "bit/s (default 800 kbit/s)")
	flag.Parse()
	var w, h int
	if _, err := fmt.Sscanf(*size, "%dx%d", &w, &h); err != nil {
		log.Fatal(err)
	}

	session, err := meeting.NewSession(*meetingURL)
	if err != nil {
		log.Fatal(err)
	}

	var streams meeting.Streams
	var video *zoom.ZoomStreams
	var once sync.Once
	stop := make(chan struct{})
	meeting.OnInterrupt(func() {
		close(stop)
		streams.Close()
	})

	panic(session.MakeWebsocketConnection(func(session *zoom.ZoomSession, message zoom.Message) error {
		switch m := message.(type) {
		case *zoom.ConferenceRosterIndication:
			for _, person := range m.Add {
				streams.AddParticipant(person.ID, person.ZoomID)
			}
		case *zoom.JoinConferenceResponse:
			// Others' cameras could be received here too; this example ignores them.
			video, err = zoom.CreateZoomVideoStreams(session, media.PacketFunc(func(*media.Packet) error { return nil }))
			if err != nil {
				return err
			}
			streams.Add(video)
		case *zoom.SharingEncryptKeyIndication:
			streams.SetKey(m.EncryptKey)
			if err := session.SetVideoMuted(false); err != nil {
				return err
			}
			once.Do(func() { go send(video, w, h, *fps, *bitrate, stop) })
		}
		return nil
	}))
}

// send encodes and sends the pattern in real time: frames -> H.264 -> the meeting.
func send(video *zoom.ZoomStreams, w, h, fps, bitrate int, stop <-chan struct{}) {
	sender, err := video.VideoSender()
	if err != nil {
		log.Fatal(err)
	}
	enc := ffmpeg.NewH264Encoder(sender, ffmpeg.H264Options{FPS: fps, Bitrate: bitrate})
	sender.OnKeyframeRequest = enc.RequestKeyframe
	defer enc.Close()
	tick := time.NewTicker(time.Second / time.Duration(fps))
	defer tick.Stop()
	log.Printf("sending %dx%d at %d fps", w, h, fps)
	for k := 0; ; k++ {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		if err := enc.WriteVideo(testpattern.Bars(w, h, k, time.Duration(k)*time.Second/time.Duration(fps))); err != nil {
			log.Printf("send: %v", err)
		}
	}
}
