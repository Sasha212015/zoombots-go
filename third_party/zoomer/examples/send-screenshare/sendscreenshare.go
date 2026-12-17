// Shares a moving test pattern (colour bars, a bouncing white square; the
// same as send-video's) as the bot's screen share. Needs FFmpeg 9 (brew
// install ffmpeg pkgconf, or the distribution's libav*-dev packages), see
// zoom/media/ffmpeg.
//
//	go run -tags nolibopusfile ./examples/send-screenshare -url '<meeting url>' [-size 1920x1080] [-fps 15] [-bitrate 2000000]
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
	size := flag.String("size", "1920x1080", "screen size")
	fps := flag.Int("fps", 15, "frames per second")
	bitrate := flag.Int("bitrate", 2000000, "bit/s")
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
	var share *zoom.ZoomStreams
	var once sync.Once
	stop := make(chan struct{})
	meeting.OnInterrupt(func() {
		close(stop)
		session.SetShareStatus(false, false)
		streams.Close()
	})

	panic(session.MakeWebsocketConnection(func(session *zoom.ZoomSession, message zoom.Message) error {
		switch m := message.(type) {
		case *zoom.ConferenceRosterIndication:
			for _, person := range m.Add {
				streams.AddParticipant(person.ID, person.ZoomID)
			}
		case *zoom.JoinConferenceResponse:
			// Others' shares could be received here too; this example ignores them.
			share, err = zoom.CreateZoomScreenShareStreams(session, media.PacketFunc(func(*media.Packet) error { return nil }))
			if err != nil {
				return err
			}
			streams.Add(share)
		case *zoom.SharingEncryptKeyIndication:
			streams.SetKey(m.EncryptKey)
			// Start sharing; the server answers with our SSRC.
			return session.SetShareStatus(true, false)
		case *zoom.SharingAssignedSendingSsrcResponse:
			log.Printf("sharing on ssrc %#x", m.SSRC)
			once.Do(func() { go send(share, uint32(m.SSRC), w, h, *fps, *bitrate, stop) })
		}
		return nil
	}))
}

// send encodes and shares the screen in real time: frames -> H.264 -> the meeting.
func send(share *zoom.ZoomStreams, ssrc uint32, w, h, fps, bitrate int, stop <-chan struct{}) {
	sender, err := share.ShareSender(ssrc)
	if err != nil {
		log.Fatal(err)
	}
	enc := ffmpeg.NewH264Encoder(sender, ffmpeg.H264Options{FPS: fps, Bitrate: bitrate})
	sender.OnKeyframeRequest = enc.RequestKeyframe
	defer enc.Close()
	tick := time.NewTicker(time.Second / time.Duration(fps))
	defer tick.Stop()
	log.Printf("sharing %dx%d at %d fps", w, h, fps)
	for k := 0; ; k++ {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		if err := enc.WriteVideo(testpattern.Bars(w, h, k, time.Duration(k)*time.Second/time.Duration(fps))); err != nil {
			log.Printf("share: %v", err)
		}
	}
}
