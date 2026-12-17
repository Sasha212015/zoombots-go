// Records the meeting's screen share with everyone's audio mixed in: one MP4
// (plain H.264 + AAC) per share session, <prefix>-share<session>.mp4, where
// the session is Zoom's (it goes up each time someone starts sharing).
// Needs FFmpeg 9 (brew install ffmpeg pkgconf, or the
// distribution's libav*-dev packages), see zoom/media/ffmpeg.
//
//	go run ./examples/record-screenshare -url '<meeting url>' [-prefix name]
package main

import (
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/examples/internal/meeting"
	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/ffmpeg"
)

func main() {
	meeting.LogToFile()
	meetingURL := flag.String("url", "", "Meeting URL")
	prefix := flag.String("prefix", time.Now().Format("2006-01-02-15-04-05"), "file name prefix")
	flag.Parse()

	session, err := meeting.NewSession(*meetingURL)
	if err != nil {
		log.Fatal(err)
	}

	// audio -> decoder -> mixer -> switch -> the current session's MP4
	audio := media.NewAudioSwitch()
	audioSink := ffmpeg.NewDecoder(nil, media.NewMixer(audio))
	// share -> one decoder + MP4 per session; the router closes a session's
	// decoder (and with it its MP4) when the next session starts.
	shareSink := media.PerSession(func(src media.Source, n int) (media.PacketSink, error) {
		path := fmt.Sprintf("%s-share%d.mp4", *prefix, n)
		log.Printf("share session %d of %d: recording to %s", n, src.UserID, path)
		mp4 := ffmpeg.NewMP4(path, ffmpeg.MP4Options{})
		audio.Set(media.AudioFunc(mp4.WriteAudio))
		return ffmpeg.NewDecoder(mp4, nil), nil
	})

	var streams meeting.Streams
	meeting.OnInterrupt(func() {
		streams.Close()
		audioSink.Close() // flushes the mixer into the current MP4
		shareSink.Close() // closes the current session's MP4
	})

	panic(session.MakeWebsocketConnection(func(session *zoom.ZoomSession, message zoom.Message) error {
		switch m := message.(type) {
		case *zoom.ConferenceRosterIndication:
			for _, person := range m.Add {
				streams.AddParticipant(person.ID, person.ZoomID)
			}
		case *zoom.JoinConferenceResponse:
			share, err := zoom.CreateZoomScreenShareStreams(session, shareSink)
			if err != nil {
				return err
			}
			streams.Add(share)
			audioStreams, err := zoom.CreateZoomAudioStreams(session, audioSink)
			if err != nil {
				return err
			}
			streams.Add(audioStreams)
		case *zoom.SharingEncryptKeyIndication:
			streams.SetKey(m.EncryptKey)
			return meeting.JoinAudio(session)
		case *zoom.SharingStatusIndication:
			resolution := 4
			return session.SharingSubscribeRequest(m.ActiveNodeID, resolution)
		}
		return nil
	}))
}
