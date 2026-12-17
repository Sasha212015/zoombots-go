package media

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func FuzzReadWAV(f *testing.F) {
	wav := func(channels, rate int, pcm []int16) []byte {
		b := []byte("RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00")
		b = binary.LittleEndian.AppendUint16(b, 1)
		b = binary.LittleEndian.AppendUint16(b, uint16(channels))
		b = binary.LittleEndian.AppendUint32(b, uint32(rate))
		b = binary.LittleEndian.AppendUint32(b, uint32(rate*channels*2))
		b = binary.LittleEndian.AppendUint16(b, uint16(channels*2))
		b = binary.LittleEndian.AppendUint16(b, 16)
		b = append(b, "data"...)
		b = binary.LittleEndian.AppendUint32(b, uint32(2*len(pcm)))
		for _, s := range pcm {
			b = binary.LittleEndian.AppendUint16(b, uint16(s))
		}
		return b
	}
	f.Add(wav(1, 48000, []int16{1, 2, 3, -4}))
	f.Add(wav(2, 16000, []int16{1, 2, 3, -4, 5}))
	path := filepath.Join(f.TempDir(), "in.wav")
	f.Fuzz(func(t *testing.T, b []byte) {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		a, err := ReadWAV(path)
		if err != nil {
			return
		}
		// what Resample(48000) would allocate; avoid running it on inputs
		// that would take the machine's memory, but flag them
		if a.SampleRate > 0 && a.Samples() > 0 {
			m := int64(a.Samples()) * 48000 / int64(a.SampleRate) * int64(a.Channels)
			if m > 1<<28 {
				t.Fatalf("a %d-byte WAV makes Resample(48000) allocate %d samples (rate %d, %d channels)", len(b), m, a.SampleRate, a.Channels)
			}
			a.Resample(48000)
		}
	})
}
