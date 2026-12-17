package rtp

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// Round trip: what we send, zoomer's own receive path decrypts back.
func TestAudioPacketizerRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	nonce := bytes.Repeat([]byte{0x07}, 16)
	userID := 0x01001c00
	p, err := NewAudioPacketizer(uint32(userID+1), key, nonce)
	if err != nil {
		t.Fatal(err)
	}
	d := NewZoomRtpDecoder(STREAM_TYPE_AUDIO)
	d.ParticipantRoster.SetSharedMeetingKey(key)
	d.ParticipantRoster.AddParticipant(userID, nonce)
	t0 := time.Unix(100, 0)
	var got [][]byte
	for i := 0; i < 60; i++ {
		opus := []byte{0x78, byte(i), byte(i * 3), 0x11, 0x22}
		msg, err := p.Packetize(opus, 960, t0.Add(time.Duration(i)*20*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		if msg[0] != 0x6b || int(binary.BigEndian.Uint16(msg[21:23])) != len(msg)-23 {
			t.Fatalf("bad wrapper %x", msg[:23])
		}
		samples, err := d.Decode(msg[23:])
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range samples {
			if s.SSRC != uint32(userID+1) {
				t.Fatalf("ssrc %x", s.SSRC)
			}
			got = append(got, s.Data)
		}
	}
	// The jitter buffer holds back the last few.
	if len(got) < 50 {
		t.Fatalf("decoded %d of 60", len(got))
	}
	for i, g := range got {
		if !bytes.Equal(g, []byte{0x78, byte(i), byte(i * 3), 0x11, 0x22}) {
			t.Fatalf("packet %d: %x", i, g)
		}
	}
}

// With WASMREF_AUDIO_SENT (tools/wasmref/audio_encode.mjs output) and the
// capture it was made from (WASMREF_AUDIO_CAPTURE, for the keys): starting
// from Zoom's counters, every packet we build from Zoom's plaintext must be
// Zoom's, byte for byte.
func TestAudioPacketizerMatchesZoom(t *testing.T) {
	sentPath, capPath := os.Getenv("WASMREF_AUDIO_SENT"), os.Getenv("WASMREF_AUDIO_CAPTURE")
	if sentPath == "" || capPath == "" {
		t.Skip("set WASMREF_AUDIO_SENT and WASMREF_AUDIO_CAPTURE")
	}
	var key, nonce []byte
	var self int
	lines := func(path string) []string {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var out []string
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			out = append(out, sc.Text())
		}
		return out
	}
	parts := map[int][]byte{}
	for _, l := range lines(capPath) {
		var r struct {
			Kind, Data string
			UserID     int `json:"user_id"`
		}
		json.Unmarshal([]byte(l), &r)
		b, _ := hex.DecodeString(r.Data)
		switch r.Kind {
		case "session":
			self = r.UserID
		case "meeting_key":
			key = b
		case "participant":
			parts[r.UserID] = b
		}
	}
	nonce = parts[self]
	d := NewZoomRtpDecoder(STREAM_TYPE_AUDIO)
	d.ParticipantRoster.SetSharedMeetingKey(key)
	for id, n := range parts {
		d.ParticipantRoster.AddParticipant(id, n)
	}
	dec, _ := d.getDecryptorFor(uint32(self + 1))
	var p *AudioPacketizer
	t0 := time.Unix(0, 0)
	n := 0
	for _, l := range lines(sentPath) {
		var r struct {
			Data  string
			Media bool
		}
		json.Unmarshal([]byte(l), &r)
		zoom, _ := hex.DecodeString(r.Data)
		if zoom[0] == 0x6c {
			if !bytes.Equal(zoom, AudioStartCommand) {
				t.Errorf("start command %x, ours %x", zoom, AudioStartCommand)
			}
			continue
		}
		rtpPkt := zoom[23:]
		payload := rtpPkt[20:]
		ct := int(binary.BigEndian.Uint16(payload[0:2]))
		iv := payload[3:15]
		plain, err := dec.Decrypt(iv, payload[16:16+ct+16])
		if err != nil {
			t.Fatalf("packet %d: %v", n, err)
		}
		ms := binary.BigEndian.Uint32(zoom[15:19])
		if p == nil {
			p, _ = NewAudioPacketizer(uint32(self+1), key, nonce)
			p.SetState(binary.BigEndian.Uint16(rtpPkt[2:4]), binary.BigEndian.Uint32(rtpPkt[4:8]), binary.BigEndian.Uint16(zoom[13:15]), binary.LittleEndian.Uint64(iv)-1, t0)
		}
		ours, err := p.Packetize(plain, 960, t0.Add(time.Duration(ms)*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(ours, zoom) {
			t.Fatalf("packet %d differs:\nours %x\nzoom %x", n, ours, zoom)
		}
		n++
	}
	t.Logf("%d packets byte-identical to Zoom's", n)
}
