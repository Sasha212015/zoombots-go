// Records the meeting's audio: everyone mixed into one WAV, and each
// speaker's own stream as Ogg Opus (no decoding needed, plays anywhere).
// Decodes with libopus (packet-loss concealment), so it needs libopus and
// the nolibopusfile tag:
//
//	go run -tags nolibopusfile ./examples/record-audio -url '<meeting url>' [-wav meeting.wav]
package main

import (
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/examples/internal/meeting"
	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/libopus"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/raw"
)

func main() {
	meeting.LogToFile()
	meetingURL := flag.String("url", "", "Meeting URL")
	stamp := time.Now().Format("2006-01-02-15-04-05")
	wavPath := flag.String("wav", stamp+".wav", "WAV file for the mixed meeting audio")
	flag.Parse()

	session, err := meeting.NewSession(*meetingURL)
	if err != nil {
		log.Fatal(err)
	}

	wav, err := media.NewWAV(*wavPath)
	if err != nil {
		log.Fatal(err)
	}
	sink := media.Tee(
		libopus.NewDecoder(media.NewMixer(wav)),
		media.PerSource(func(s media.Source) (media.PacketSink, error) {
			return raw.NewOggOpus(fmt.Sprintf("%s-%d.ogg", stamp, s.UserID))
		}),
	)

	var streams meeting.Streams
	meeting.OnInterrupt(func() {
		streams.Close()
		sink.Close()
		log.Printf("wrote %v (%v)", *wavPath, wav.Duration())
	})

	panic(session.MakeWebsocketConnection(func(session *zoom.ZoomSession, message zoom.Message) error {
		switch m := message.(type) {
		case *zoom.ConferenceRosterIndication:
			for _, person := range m.Add {
				streams.AddParticipant(person.ID, person.ZoomID)
			}
		case *zoom.JoinConferenceResponse:
			audio, err := zoom.CreateZoomAudioStreams(session, sink)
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
