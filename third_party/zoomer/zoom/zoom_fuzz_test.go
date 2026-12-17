package zoom

import "testing"

func FuzzParseZoomMeetingUrl(f *testing.F) {
	f.Add("https://us05web.zoom.us/j/18456188?pwd=abcdef")
	f.Add("https://zoom.us/j/123?pwd=x&pwd=y")
	f.Add("https://zoom.us/j/123")
	f.Fuzz(func(t *testing.T, u string) {
		ParseZoomMeetingUrl(u)
	})
}

// opusSamples: a whole number of 2.5 ms frames, at most 120 ms (RFC 6716
// 3.2.5), for any packet.
func FuzzOpusSamples(f *testing.F) {
	f.Add([]byte{0x78, 0x01})
	f.Add([]byte{0xfb, 0x03})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, p []byte) {
		n := opusSamples(p)
		if n < 120 || n > 5760 || n%120 != 0 {
			t.Fatalf("opusSamples(%x) = %d", p, n)
		}
	})
}

// hasIDR against a straightforward scan for 00 00 01 followed by a type-5
// NAL header.
func FuzzHasIDR(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 0x65, 1})
	f.Add([]byte{0, 0, 1, 0x41, 0, 0, 1, 0x65})
	f.Add([]byte{0, 0, 1, 0, 0, 1, 0x25})
	f.Fuzz(func(t *testing.T, au []byte) {
		want := false
		for i := 0; i+3 < len(au); i++ {
			if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 && au[i+3]&0x1f == 5 {
				want = true
			}
		}
		if got := hasIDR(au); got != want {
			t.Fatalf("hasIDR(%x) = %v, want %v", au, got, want)
		}
	})
}
