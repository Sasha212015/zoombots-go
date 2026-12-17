package media

import (
	"encoding/binary"
	"io/ioutil"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestTimeline(t *testing.T) {
	tl := NewTimeline()
	t0 := time.Unix(1000, 0)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	// Share: the join keyframe has a stale timestamp (121 s old), then 200 ms frames.
	steps := []struct {
		ssrc    uint32
		ts      uint32
		rate    int
		arrival time.Duration
		want    time.Duration
	}{
		{1, 5000, 90000, 0, 0},
		{1, 5000 + 121*90000, 90000, ms(400), ms(400)},               // jump: re-anchored at arrival
		{1, 5000 + 121*90000 + 18000, 90000, ms(650), ms(600)},       // RTP time, not jittery arrival
		{2, 777, 48000, ms(500), ms(500)},                            // a second stream anchors at its arrival
		{2, 777 + 960, 48000, ms(540), ms(520)},                      // 20 ms of audio
		{1, 100, 90000, ms(6000), ms(6000)},                          // share restarted: timestamps start over
		{1, 100 + 18000, 90000, ms(6200), ms(6200)},                  //
		{2, 777 + 960 + 48000*30, 48000, ms(10000), ms(10000)},       // 30 s jump: re-anchored
		{2, 777 + 960 + 48000*30 + 960, 48000, ms(15000), ms(15000)}, // 5 s late: drift, re-anchored
	}
	for i, st := range steps {
		if got := tl.PTS(st.ssrc, st.ts, st.rate, at(st.arrival)); got != st.want {
			t.Fatalf("step %d: PTS %v, want %v", i, got, st.want)
		}
	}
	// A stale first frame (Zoom's cached join keyframe, 0.74 s old) must not
	// delay the stream: the next frames line up with their arrival.
	tl2 := NewTimeline()
	tl2.PTS(9, 0, 90000, at(0))
	if got := tl2.PTS(9, 888*90, 90000, at(ms(146))); got != ms(146) {
		t.Fatalf("after a stale first frame: PTS %v, want 146ms", got)
	}
	if got := tl2.PTS(9, 925*90, 90000, at(ms(190))); got != ms(183) {
		t.Fatalf("PTS %v, want 183ms", got)
	}
	// Never backwards within a stream.
	if got := tl.PTS(1, 50, 90000, at(ms(6300))); got < ms(6200) {
		t.Fatalf("PTS went back to %v", got)
	}
}

func tone(v int16, n int) []int16 {
	pcm := make([]int16, n)
	for i := range pcm {
		pcm[i] = v
	}
	return pcm
}

func stereo(l, r int16, n int) []int16 {
	pcm := make([]int16, 2*n)
	for i := 0; i < n; i++ {
		pcm[2*i], pcm[2*i+1] = l, r
	}
	return pcm
}

func TestMixer(t *testing.T) {
	var out []*AudioFrame
	m := NewMixer(AudioFunc(func(f *AudioFrame) error { out = append(out, f); return nil }))
	m.Latency = ms(40)
	a := Source{Kind: Audio, SSRC: 1}
	b := Source{Kind: Audio, SSRC: 2}
	w := func(src Source, pts time.Duration, pcm []int16, ch int) {
		if err := m.WriteAudio(&AudioFrame{Source: src, PTS: pts, SampleRate: 48000, Channels: ch, PCM: pcm}); err != nil {
			t.Fatal(err)
		}
	}
	w(a, 0, tone(1000, 960), 1)
	w(b, ms(10), tone(32000, 960), 1)      // overlaps a by 10 ms; sum clips
	w(a, ms(20), tone(1000, 960), 1)       //
	w(b, ms(30), stereo(200, 400, 960), 2) // downmixed to 300
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	var pcm []int16
	for i, f := range out {
		if want := time.Duration(len(pcm)) * time.Second / 48000; f.PTS != want {
			t.Fatalf("frame %d at %v, want %v (contiguous)", i, f.PTS, want)
		}
		pcm = append(pcm, f.PCM...)
	}
	if len(pcm) != 48*50 {
		t.Fatalf("%d samples, want 50 ms", len(pcm))
	}
	check := func(at time.Duration, want int16) {
		if got := pcm[int(at/time.Millisecond)*48]; got != want {
			t.Errorf("sample at %v = %d, want %d", at, got, want)
		}
	}
	check(ms(5), 1000)
	check(ms(15), 32767) // 1000 + 32000, clipped
	check(ms(25), 32767)
	check(ms(35), 1300)
	check(ms(45), 300)
}

func TestMixerLongSilence(t *testing.T) {
	var out []*AudioFrame
	m := NewMixer(AudioFunc(func(f *AudioFrame) error { out = append(out, f); return nil }))
	m.WriteAudio(&AudioFrame{PTS: 0, SampleRate: 48000, Channels: 1, PCM: tone(1, 960)})
	m.WriteAudio(&AudioFrame{PTS: time.Minute, SampleRate: 48000, Channels: 1, PCM: tone(1, 960)})
	m.Close()
	total := 0
	for _, f := range out {
		total += f.Samples()
	}
	if total != 2*960 || out[len(out)-1].PTS != time.Minute {
		t.Fatalf("buffered the silence: %d samples, last at %v", total, out[len(out)-1].PTS)
	}
}

func TestWAVFillsGaps(t *testing.T) {
	dir, _ := ioutil.TempDir("", "media")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.wav")
	w, err := NewWAV(path)
	if err != nil {
		t.Fatal(err)
	}
	w.WriteAudio(&AudioFrame{PTS: ms(1000), SampleRate: 48000, Channels: 1, PCM: tone(5, 960)})
	w.WriteAudio(&AudioFrame{PTS: ms(1100), SampleRate: 48000, Channels: 1, PCM: tone(7, 960)}) // 80 ms gap
	w.WriteAudio(&AudioFrame{PTS: ms(1110), SampleRate: 48000, Channels: 1, PCM: tone(9, 960)}) // overlaps 10 ms
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := ioutil.ReadFile(path)
	if string(b[:4]) != "RIFF" || binary.LittleEndian.Uint32(b[40:]) != uint32(len(b)-44) {
		t.Fatal("bad header")
	}
	pcm := make([]int16, (len(b)-44)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(b[44+2*i:]))
	}
	if len(pcm) != 48*130 {
		t.Fatalf("%d samples, want 130 ms", len(pcm))
	}
	for _, c := range []struct {
		at   int
		want int16
	}{{10, 5}, {50, 0}, {105, 7}, {125, 9}} {
		if pcm[c.at*48] != c.want {
			t.Errorf("at %d ms: %d, want %d", c.at, pcm[c.at*48], c.want)
		}
	}
}

type recorder struct {
	pkts   []*Packet
	closed int
}

func (r *recorder) WritePacket(p *Packet) error { r.pkts = append(r.pkts, p); return nil }
func (r *recorder) Close() error                { r.closed++; return nil }

func TestPerUserTeeKinds(t *testing.T) {
	users := map[int]*recorder{}
	perUser := PerUser(func(id int) (PacketSink, error) {
		r := &recorder{}
		users[id] = r
		return r, nil
	})
	shares := &recorder{}
	sink := Tee(perUser, Kinds(shares, Share))
	for _, p := range []*Packet{
		{Source: Source{Kind: Audio, SSRC: 0x01000401, UserID: 0x01000400}},
		{Source: Source{Kind: Video, SSRC: 0x01000402, UserID: 0x01000400}},
		{Source: Source{Kind: Share, SSRC: 0x01001003, UserID: 0x01001000}},
	} {
		if err := sink.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	if len(users) != 2 || len(users[0x01000400].pkts) != 2 || len(shares.pkts) != 1 {
		t.Fatalf("routing: %d users, %d share packets", len(users), len(shares.pkts))
	}
	sink.Close()
	sink.Close()
	if users[0x01000400].closed != 1 || shares.closed != 1 {
		t.Fatal("sinks not closed exactly once")
	}
	if err := perUser.WritePacket(&Packet{}); err != ErrClosed {
		t.Fatalf("write after close: %v", err)
	}
}

type rec struct {
	name   string
	pkts   int
	closed int
	log    *[]string
}

func (r *rec) WritePacket(p *Packet) error { r.pkts++; return nil }
func (r *rec) Close() error                { r.closed++; *r.log = append(*r.log, "close "+r.name); return nil }

func TestPerSessionSplitsAndCloses(t *testing.T) {
	var log []string
	sinks := map[int]*rec{}
	share := Source{Kind: Share, SSRC: 0x01000403, UserID: 0x01000400}
	r := PerSession(func(src Source, n int) (PacketSink, error) {
		log = append(log, "open "+string(rune('0'+n)))
		sinks[n] = &rec{name: string(rune('0' + n)), log: &log}
		return sinks[n], nil
	})
	for _, n := range []int{2, 2, 3, 3, 3} {
		if err := r.WritePacket(&Packet{Source: share, Session: n}); err != nil {
			t.Fatal(err)
		}
	}
	// session 3's sink is opened before session 2's is closed
	if want := "open 2,open 3,close 2"; join(log) != want {
		t.Fatalf("%s, want %s", join(log), want)
	}
	if sinks[2].pkts != 2 || sinks[3].pkts != 3 {
		t.Fatalf("packets %d %d", sinks[2].pkts, sinks[3].pkts)
	}
	r.Close()
	if sinks[2].closed != 1 || sinks[3].closed != 1 {
		t.Fatal("not closed exactly once")
	}
}

// Returning the same sink for a new key merges: it stays open.
func TestRouteMerge(t *testing.T) {
	var log []string
	one := &rec{name: "one", log: &log}
	share := Source{Kind: Share, SSRC: 7}
	r := PerSession(func(Source, int) (PacketSink, error) { return one, nil })
	r.WritePacket(&Packet{Source: share, Session: 1})
	r.WritePacket(&Packet{Source: share, Session: 2})
	if one.closed != 0 || one.pkts != 2 {
		t.Fatalf("merged sink closed=%d pkts=%d", one.closed, one.pkts)
	}
	r.Close()
	if one.closed != 1 {
		t.Fatal("not closed")
	}
}

func TestAudioSwitch(t *testing.T) {
	var a, b int
	sw := NewAudioSwitch()
	f := &AudioFrame{SampleRate: 48000, Channels: 1, PCM: make([]int16, 10)}
	sw.WriteAudio(f) // no target: dropped
	sw.Set(AudioFunc(func(*AudioFrame) error { a++; return nil }))
	sw.WriteAudio(f)
	sw.Set(AudioFunc(func(*AudioFrame) error { b++; return ErrClosed }))
	if err := sw.WriteAudio(f); err != nil || a != 1 || b != 1 {
		t.Fatalf("a=%d b=%d err=%v", a, b, err)
	}
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}

func TestReadWAVResample(t *testing.T) {
	dir, _ := ioutil.TempDir("", "media")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "in.wav")
	w, _ := NewWAV(path)
	w.WriteAudio(&AudioFrame{SampleRate: 16000, Channels: 2, PCM: stereo(1000, -1000, 1600)})
	w.Close()
	f, err := ReadWAV(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.SampleRate != 16000 || f.Channels != 2 || f.Samples() != 1600 || f.PCM[1] != -1000 {
		t.Fatalf("read %d Hz %d ch %d samples", f.SampleRate, f.Channels, f.Samples())
	}
	r := f.Resample(48000)
	if r.Samples() != 4800 || r.PCM[100] != 1000 || r.Duration() != 100*time.Millisecond {
		t.Fatalf("resampled %d samples", r.Samples())
	}
}
