package crypto

import (
	"bytes"
	"io"
	"log"
	"os"
	"testing"
)

// Unmarshal on garbage: no panic; what it accepts marshals back to the
// bytes it read (the 0x00 suffix byte aside).
func FuzzRtpEncryptedPayloadUnmarshal(f *testing.F) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	iv := bytes.Repeat([]byte{9}, 12)
	ok := NewRtpEncryptedPayload(0, iv, bytes.Repeat([]byte{0xab}, 40)).Marshal()
	f.Add(ok)
	f.Add(append(append([]byte(nil), ok...), 1, 2, 3))
	f.Add(ok[:20])
	f.Fuzz(func(t *testing.T, b []byte) {
		p := &RtpEncryptedPayload{}
		if err := p.Unmarshal(b); err != nil {
			return
		}
		if len(p.IV) != LEN_IV || len(p.Tag) != LEN_TAG || len(p.Ciphertext) != int(p.LenCiphertext) {
			t.Fatalf("IV %d, tag %d, ciphertext %d (length %d)", len(p.IV), len(p.Tag), len(p.Ciphertext), p.LenCiphertext)
		}
		m := p.Marshal()
		n := LEN_HEADER + len(p.Ciphertext) + LEN_TAG
		want := append([]byte(nil), b[:n]...)
		want[LEN_HEADER-1] = 0
		if !bytes.Equal(m, want) {
			t.Fatalf("Marshal(Unmarshal(%x)) = %x", b, m)
		}
	})
}
