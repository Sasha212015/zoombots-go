// Records every participant's camera and voice into their own MP4
// (<user id>.mp4, plain H.264 + AAC). Needs FFmpeg 9 (brew install ffmpeg pkgconf, or the
// distribution's libav*-dev packages), see zoom/media/ffmpeg.
//
//	go run ./examples/record-video -url '<meeting url>'
package main

import (
	"flag"
	"fmt"
	"log"

	"github.com/RealKeyboardWarrior/zoomer/examples/internal/meeting"
	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/ffmpeg"
)

func main() {
	meeting.LogToFile()
	meetingURL := flag.String("url", "", "Meeting URL")
	flag.Parse()

	session, err := meeting.NewSession(*meetingURL)
	if err != nil {
		log.Fatal(err)
	}

	// One sink per participant, shared by the video and the audio stream,
	// so each person's camera and voice end up in the same file.
	perUser := media.PerUser(func(userID int) (media.PacketSink, error) {
		path := fmt.Sprintf("%d.mp4", userID)
		log.Printf("recording participant %d to %s", userID, path)
		mp4 := ffmpeg.NewMP4(path, ffmpeg.MP4Options{})
		return ffmpeg.NewDecoder(mp4, mp4), nil
	})

	var streams meeting.Streams
	meeting.OnInterrupt(func() {
		streams.Close()
		perUser.Close()
	})

	panic(session.MakeWebsocketConnection(func(session *zoom.ZoomSession, message zoom.Message) error {
		switch m := message.(type) {
		case *zoom.ConferenceRosterIndication:
			for _, person := range m.Add {
				streams.AddParticipant(person.ID, person.ZoomID)
				// Cameras already on when we join only show up here, not in Update.
				if person.ID != session.JoinInfo.UserID && person.BVideoOn {
					session.VideoSubscribeRequest(person.ID, 4)
				}
			}
			for _, person := range m.Update {
				if person.ID != session.JoinInfo.UserID && person.BVideoOn {
					session.VideoSubscribeRequest(person.ID, 4)
				}
			}
		case *zoom.JoinConferenceResponse:
			video, err := zoom.CreateZoomVideoStreams(session, perUser)
			if err != nil {
				return err
			}
			streams.Add(video)
			audio, err := zoom.CreateZoomAudioStreams(session, perUser)
			if err != nil {
				return err
			}
			streams.Add(audio)
		case *zoom.SharingEncryptKeyIndication:
			streams.SetKey(m.EncryptKey)
			return meeting.JoinAudio(session)
		}
		return nil
	}))
}
