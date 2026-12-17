// Speaks in a meeting: plays a WAV file (or, without one, a few chimes) as
// the bot's microphone. Encodes with libopus, so it needs libopus and the
// nolibopusfile tag:
//
//	go run -tags nolibopusfile ./examples/send-audio -url '<meeting url>' [-wav speech.wav] [-loop]
package main

import (
	"flag"
	"log"
	"math"
	"sync"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/examples/internal/meeting"
	"github.com/RealKeyboardWarrior/zoomer/zoom"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/libopus"
)

func main() {
	meeting.LogToFile()
	meetingURL := flag.String("url", "", "Meeting URL")
	wavPath := flag.String("wav", "", "16-bit PCM WAV file to play (default: chimes)")
	loop := flag.Bool("loop", false, "play it again and again")
	flag.Parse()

	clip := chimes()
	if *wavPath != "" {
		f, err := media.ReadWAV(*wavPath)
		if err != nil {
			log.Fatal(err)
		}
		clip = f.Resample(48000)
	}

	session, err := meeting.NewSession(*meetingURL)
	if err != nil {
		log.Fatal(err)
	}

	var streams meeting.Streams
	var audio *zoom.ZoomStreams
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
			// What others say is received too; this example ignores it.
			audio, err = zoom.CreateZoomAudioStreams(session, media.PacketFunc(func(*media.Packet) error { return nil }))
			if err != nil {
				return err
			}
			streams.Add(audio)
		case *zoom.SharingEncryptKeyIndication:
			streams.SetKey(m.EncryptKey)
			if err := meeting.JoinAudio(session); err != nil {
				return err
			}
			if err := session.SetAudioMuted(false); err != nil {
				return err
			}
			once.Do(func() { go play(audio, clip, *loop, stop) })
		}
		return nil
	}))
}

// play sends clip in real time, 20 ms at a time: PCM -> Opus -> the meeting.
func play(audio *zoom.ZoomStreams, clip *media.AudioFrame, loop bool, stop <-chan struct{}) {
	sender, err := audio.AudioSender()
	if err != nil {
		log.Fatal(err)
	}
	enc, err := libopus.NewEncoder(sender)
	if err != nil {
		log.Fatal(err)
	}
	defer enc.Close()
	const chunk = libopus.FrameSamples
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	ch := clip.Channels
	var pts time.Duration
	for {
		log.Printf("playing %v of audio", clip.Duration())
		for i := 0; i+chunk <= clip.Samples(); i += chunk {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			f := &media.AudioFrame{PTS: pts, SampleRate: 48000, Channels: ch, PCM: clip.PCM[i*ch : (i+chunk)*ch]}
			if err := enc.WriteAudio(f); err != nil {
				log.Printf("send: %v", err)
			}
			pts += 20 * time.Millisecond
		}
		if !loop {
			log.Printf("done")
			return
		}
	}
}

// chimes: three soft notes, then silence, about 4 s.
func chimes() *media.AudioFrame {
	const rate = 48000
	pcm := make([]int16, 4*rate)
	for k, freq := range []float64{523.25, 659.25, 783.99} {
		start := k * rate * 3 / 4
		for i := 0; i < rate*3/2 && start+i < len(pcm); i++ {
			t := float64(i) / rate
			env := math.Exp(-3 * t)
			pcm[start+i] += int16(9000 * env * math.Sin(2*math.Pi*freq*t))
		}
	}
	return &media.AudioFrame{SampleRate: rate, Channels: 1, PCM: pcm}
}
