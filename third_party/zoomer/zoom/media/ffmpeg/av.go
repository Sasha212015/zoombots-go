package ffmpeg

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/media/h264sc"
	"github.com/asticode/go-astiav"
)

// The FFmpeg side, on go-astiav: decoders, the MP4 writer and the H.264
// encoder.

var quietOnce sync.Once

// quiet: FFmpeg's chatter (rate-control notes, concealment) would flood the log.
func quiet() {
	quietOnce.Do(func() {
		if astiav.GetLogLevel() > astiav.LogLevelError {
			astiav.SetLogLevel(astiav.LogLevelError)
		}
	})
}

func avErr(op string, err error) error { return fmt.Errorf("ffmpeg: %s: %w", op, err) }

// --- decoding

type avDec struct {
	ctx   *astiav.CodecContext
	pkt   *astiav.Packet
	frame *astiav.Frame
	audio bool
	conv  *h264sc.Converter // screen share: to standard H.264 first
}

func openDec(codec media.Codec, channels int) (*avDec, error) {
	quiet()
	id := astiav.CodecIDH264
	if codec == media.Opus {
		id = astiav.CodecIDOpus
	}
	c := astiav.FindDecoder(id)
	if c == nil {
		return nil, errors.New("decoder not found")
	}
	d := &avDec{ctx: astiav.AllocCodecContext(c), pkt: astiav.AllocPacket(), frame: astiav.AllocFrame(), audio: codec == media.Opus}
	if codec == media.Opus {
		d.ctx.SetSampleRate(48000)
		if channels == 2 {
			d.ctx.SetChannelLayout(astiav.ChannelLayoutStereo)
		} else {
			d.ctx.SetChannelLayout(astiav.ChannelLayoutMono)
		}
	} else {
		// One thread: pictures come out as soon as they are complete.
		d.ctx.SetThreadCount(1)
		d.ctx.SetFlags(d.ctx.Flags().Add(astiav.CodecContextFlagLowDelay))
	}
	if codec == media.ZoomShare {
		d.conv = h264sc.NewConverter()
	}
	if err := d.ctx.Open(c, nil); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

// send one access unit / Opus packet; nil flushes.
func (d *avDec) send(data []byte, pts int64) error {
	if data == nil {
		return d.ctx.SendPacket(nil)
	}
	if d.conv != nil {
		var err error
		if data, err = d.conv.Convert(data); err != nil {
			return err
		}
	}
	d.pkt.Unref()
	if err := d.pkt.FromData(data); err != nil {
		return err
	}
	d.pkt.SetPts(pts)
	d.pkt.SetDts(pts)
	return d.ctx.SendPacket(d.pkt)
}

// receive: a decoded frame in d.frame (true), or none for now (false, nil).
func (d *avDec) receive() (bool, error) {
	d.frame.Unref()
	err := d.ctx.ReceiveFrame(d.frame)
	if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
		return false, nil
	}
	return err == nil, err
}

// picture copies d.frame into a VideoFrame.
func (d *avDec) picture() (*media.VideoFrame, error) {
	f := d.frame
	pf := f.PixelFormat()
	if pf != astiav.PixelFormatYuv420P && pf != astiav.PixelFormatYuvj420P {
		return nil, fmt.Errorf("pixel format %s", pf)
	}
	b, err := f.Data().Bytes(1)
	if err != nil {
		return nil, err
	}
	w, h := f.Width(), f.Height()
	cs := ((w + 1) / 2) * ((h + 1) / 2)
	if len(b) < w*h+2*cs {
		return nil, errors.New("short picture")
	}
	return &media.VideoFrame{Width: w, Height: h, Y: b[: w*h : w*h], U: b[w*h : w*h+cs : w*h+cs], V: b[w*h+cs : w*h+2*cs],
		FullRange: pf == astiav.PixelFormatYuvj420P || f.ColorRange() == astiav.ColorRangeJpeg}, nil
}

// samples converts d.frame to interleaved s16.
func (d *avDec) samples() ([]int16, int, int, error) {
	f := d.frame
	ch, n := f.ChannelLayout().Channels(), f.NbSamples()
	b, err := f.Data().Bytes(1)
	if err != nil {
		return nil, 0, 0, err
	}
	sf := f.SampleFormat()
	planar := sf == astiav.SampleFormatFltp || sf == astiav.SampleFormatS16P || sf == astiav.SampleFormatS32P
	size := 4
	if sf == astiav.SampleFormatS16 || sf == astiav.SampleFormatS16P {
		size = 2
	}
	if len(b) < ch*n*size {
		return nil, 0, 0, errors.New("short audio frame")
	}
	pcm := make([]int16, ch*n)
	for i := 0; i < n; i++ {
		for c := 0; c < ch; c++ {
			idx := i*ch + c
			if planar {
				idx = c*n + i
			}
			p := b[idx*size:]
			var v int
			switch sf {
			case astiav.SampleFormatFlt, astiav.SampleFormatFltp:
				x := float64(math.Float32frombits(binary.LittleEndian.Uint32(p))) * 32768
				v = int(math.Round(math.Max(-32768, math.Min(32767, x))))
			case astiav.SampleFormatS16, astiav.SampleFormatS16P:
				v = int(int16(binary.LittleEndian.Uint16(p)))
			case astiav.SampleFormatS32, astiav.SampleFormatS32P:
				v = int(int32(binary.LittleEndian.Uint32(p)) >> 16)
			default:
				return nil, 0, 0, fmt.Errorf("sample format %s", sf)
			}
			pcm[i*ch+c] = int16(v)
		}
	}
	return pcm, ch, f.SampleRate(), nil
}

func (d *avDec) close() {
	if d.ctx != nil {
		d.ctx.Free()
	}
	d.pkt.Free()
	d.frame.Free()
}

// --- pictures into frames

// i420 returns f's planes packed (alignment 1), as FrameData.SetBytes wants them.
func i420Bytes(f *media.VideoFrame) []byte {
	cw, ch := (f.Width+1)/2, (f.Height+1)/2
	b := make([]byte, 0, f.Width*f.Height+2*cw*ch)
	b = append(b, f.Y[:f.Width*f.Height]...)
	b = append(b, f.U[:cw*ch]...)
	return append(b, f.V[:cw*ch]...)
}

// picFrame puts f into dst (allocated w x h, yuv420p), scaling if needed.
type picFrame struct {
	dst *astiav.Frame
	src *astiav.Frame
	sws *astiav.SoftwareScaleContext
	sw  int
	sh  int
}

func newPicFrame(w, h int, full bool) (*picFrame, error) {
	p := &picFrame{dst: astiav.AllocFrame()}
	p.dst.SetPixelFormat(astiav.PixelFormatYuv420P)
	p.dst.SetWidth(w)
	p.dst.SetHeight(h)
	if full {
		p.dst.SetColorRange(astiav.ColorRangeJpeg)
	}
	if err := p.dst.AllocBuffer(0); err != nil {
		p.free()
		return nil, err
	}
	return p, nil
}

func (p *picFrame) set(f *media.VideoFrame) error {
	if err := p.dst.MakeWritable(); err != nil {
		return err
	}
	if f.Width == p.dst.Width() && f.Height == p.dst.Height() {
		return p.dst.Data().SetBytes(i420Bytes(f), 1)
	}
	if p.src == nil || p.sw != f.Width || p.sh != f.Height {
		p.freeScaler()
		p.src = astiav.AllocFrame()
		p.src.SetPixelFormat(astiav.PixelFormatYuv420P)
		p.src.SetWidth(f.Width)
		p.src.SetHeight(f.Height)
		if err := p.src.AllocBuffer(0); err != nil {
			return err
		}
		var err error
		p.sws, err = astiav.CreateSoftwareScaleContext(f.Width, f.Height, astiav.PixelFormatYuv420P,
			p.dst.Width(), p.dst.Height(), astiav.PixelFormatYuv420P,
			astiav.NewSoftwareScaleContextFlags(astiav.SoftwareScaleContextFlagBicubic))
		if err != nil {
			return err
		}
		p.sw, p.sh = f.Width, f.Height
	}
	if err := p.src.MakeWritable(); err != nil {
		return err
	}
	if err := p.src.Data().SetBytes(i420Bytes(f), 1); err != nil {
		return err
	}
	return p.sws.ScaleFrame(p.src, p.dst)
}

func (p *picFrame) freeScaler() {
	if p.sws != nil {
		p.sws.Free()
		p.sws = nil
	}
	if p.src != nil {
		p.src.Free()
		p.src = nil
	}
}

func (p *picFrame) free() {
	p.freeScaler()
	p.dst.Free()
}

// --- H.264 encoders

// h264Encoder finds an H.264 encoder: OpenH264 (what Zoom's own share
// encoder output matches, and BSD licensed) if this FFmpeg has it, else
// libx264, else the platform's.
func h264Encoder() (*astiav.Codec, error) {
	for _, n := range []string{"libopenh264", "libx264", "h264_videotoolbox"} {
		if c := astiav.FindEncoderByName(n); c != nil {
			return c, nil
		}
	}
	return nil, errors.New("no H.264 encoder (FFmpeg built without libopenh264 and libx264)")
}

// encoderOptions: for sending (live), what Zoom takes as is: baseline
// profile, no B-frames, one slice per picture, SPS/PPS in front of every
// keyframe (FFmpeg's libx264 repeats them without a global header).
func encoderOptions(c *astiav.Codec, live bool) *astiav.Dictionary {
	d := astiav.NewDictionary()
	if c.Name() == "libx264" {
		d.Set("preset", "veryfast", 0)
		if live {
			d.Set("profile", "baseline", 0)
			d.Set("tune", "zerolatency", 0)
			d.Set("x264-params", "sliced-threads=0", 0)
		}
	}
	if c.Name() == "h264_videotoolbox" && live {
		d.Set("profile", "baseline", 0)
		d.Set("realtime", "1", 0)
	}
	return d
}

// --- MP4

type avMP4 struct {
	fc  *astiav.FormatContext
	ioc *astiav.IOContext
	pkt *astiav.Packet

	venc  *astiav.CodecContext
	vst   *astiav.Stream
	vpic  *picFrame
	vlast int64

	aenc   *astiav.CodecContext
	ast    *astiav.Stream
	aframe *astiav.Frame
	alast  int64

	headerWritten bool
}

func openMP4(path string, width, height int, full bool, videoBitrate, sampleRate, channels, audioBitrate int) (_ *avMP4, err error) {
	quiet()
	w := &avMP4{pkt: astiav.AllocPacket(), vlast: math.MinInt64, alast: math.MinInt64}
	defer func() {
		if err != nil {
			w.close()
		}
	}()
	if w.fc, err = astiav.AllocOutputFormatContext(nil, "mp4", path); err != nil {
		return nil, err
	}
	global := w.fc.OutputFormat().Flags().Has(astiav.IOFormatFlagGlobalheader)
	if width > 0 && height > 0 {
		c, err := h264Encoder()
		if err != nil {
			return nil, err
		}
		w.venc = astiav.AllocCodecContext(c)
		w.venc.SetWidth(width &^ 1)
		w.venc.SetHeight(height &^ 1)
		w.venc.SetPixelFormat(astiav.PixelFormatYuv420P)
		if full {
			w.venc.SetColorRange(astiav.ColorRangeJpeg)
		} else {
			w.venc.SetColorRange(astiav.ColorRangeMpeg)
		}
		w.venc.SetTimeBase(astiav.NewRational(1, 90000))
		// Zoom's video is variable frame rate; this is for the rate control.
		w.venc.SetFramerate(astiav.NewRational(30, 1))
		if videoBitrate <= 0 {
			videoBitrate = 2000000
		}
		w.venc.SetBitRate(int64(videoBitrate))
		w.venc.SetGopSize(300)
		if global {
			w.venc.SetFlags(w.venc.Flags().Add(astiav.CodecContextFlagGlobalHeader))
		}
		opts := encoderOptions(c, false)
		defer opts.Free()
		if err = w.venc.Open(c, opts); err != nil {
			return nil, err
		}
		if w.vst = w.fc.NewStream(nil); w.vst == nil {
			return nil, errors.New("new stream")
		}
		if err = w.venc.ToCodecParameters(w.vst.CodecParameters()); err != nil {
			return nil, err
		}
		w.vst.SetTimeBase(w.venc.TimeBase())
		if w.vpic, err = newPicFrame(w.venc.Width(), w.venc.Height(), full); err != nil {
			return nil, err
		}
	}
	if sampleRate > 0 {
		c := astiav.FindEncoder(astiav.CodecIDAac)
		if c == nil {
			return nil, errors.New("no AAC encoder")
		}
		w.aenc = astiav.AllocCodecContext(c)
		w.aenc.SetSampleRate(sampleRate)
		w.aenc.SetSampleFormat(astiav.SampleFormatFltp)
		layout := astiav.ChannelLayoutMono
		if channels == 2 {
			layout = astiav.ChannelLayoutStereo
		}
		w.aenc.SetChannelLayout(layout)
		if audioBitrate <= 0 {
			audioBitrate = 64000 * layout.Channels()
		}
		w.aenc.SetBitRate(int64(audioBitrate))
		w.aenc.SetTimeBase(astiav.NewRational(1, sampleRate))
		if global {
			w.aenc.SetFlags(w.aenc.Flags().Add(astiav.CodecContextFlagGlobalHeader))
		}
		if err = w.aenc.Open(c, nil); err != nil {
			return nil, err
		}
		if w.ast = w.fc.NewStream(nil); w.ast == nil {
			return nil, errors.New("new stream")
		}
		if err = w.aenc.ToCodecParameters(w.ast.CodecParameters()); err != nil {
			return nil, err
		}
		w.ast.SetTimeBase(w.aenc.TimeBase())
		w.aframe = astiav.AllocFrame()
		w.aframe.SetSampleFormat(astiav.SampleFormatFltp)
		w.aframe.SetNbSamples(w.aenc.FrameSize())
		w.aframe.SetSampleRate(sampleRate)
		w.aframe.SetChannelLayout(layout)
		if err = w.aframe.AllocBuffer(0); err != nil {
			return nil, err
		}
	}
	if w.ioc, err = astiav.OpenIOContext(path, astiav.NewIOContextFlags(astiav.IOContextFlagWrite), nil, nil); err != nil {
		return nil, err
	}
	w.fc.SetPb(w.ioc)
	// Fragmented MP4, a fragment every 2 s: the file stays playable if
	// zoomer stops without closing it.
	opts := astiav.NewDictionary()
	defer opts.Free()
	opts.Set("movflags", "+empty_moov+default_base_moof", 0)
	opts.Set("frag_duration", "2000000", 0)
	if err = w.fc.WriteHeader(opts); err != nil {
		return nil, err
	}
	w.headerWritten = true
	return w, nil
}

func (w *avMP4) drain(enc *astiav.CodecContext, st *astiav.Stream) error {
	for {
		w.pkt.Unref()
		err := enc.ReceivePacket(w.pkt)
		if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
			return nil
		}
		if err != nil {
			return err
		}
		w.pkt.RescaleTs(enc.TimeBase(), st.TimeBase())
		w.pkt.SetStreamIndex(st.Index())
		if err := w.fc.WriteInterleavedFrame(w.pkt); err != nil {
			return err
		}
	}
}

// video encodes a picture at pts (1/90000).
func (w *avMP4) video(f *media.VideoFrame, pts int64) error {
	if w.venc == nil {
		return errors.New("no video track")
	}
	if err := w.vpic.set(f); err != nil {
		return err
	}
	// MP4 needs increasing timestamps.
	if w.vlast != math.MinInt64 && pts <= w.vlast {
		pts = w.vlast + 1
	}
	w.vlast = pts
	w.vpic.dst.SetPts(pts)
	w.vpic.dst.SetPictureType(astiav.PictureTypeNone)
	if err := w.venc.SendFrame(w.vpic.dst); err != nil {
		return err
	}
	return w.drain(w.venc, w.vst)
}

func (w *avMP4) audioFrameSize() int {
	if w.aenc == nil {
		return 0
	}
	return w.aenc.FrameSize()
}

// audio encodes exactly audioFrameSize() interleaved samples per channel at pts (samples).
func (w *avMP4) audio(pcm []int16, pts int64) error {
	if w.aenc == nil {
		return errors.New("no audio track")
	}
	if err := w.aframe.MakeWritable(); err != nil {
		return err
	}
	ch, n := w.aenc.ChannelLayout().Channels(), w.aenc.FrameSize()
	b := make([]byte, 4*ch*n)
	for c := 0; c < ch; c++ {
		for i := 0; i < n; i++ {
			binary.LittleEndian.PutUint32(b[4*(c*n+i):], math.Float32bits(float32(pcm[i*ch+c])/32768))
		}
	}
	if err := w.aframe.Data().SetBytes(b, 1); err != nil {
		return err
	}
	if w.alast != math.MinInt64 && pts < w.alast+int64(n) {
		pts = w.alast + int64(n)
	}
	w.alast = pts
	w.aframe.SetPts(pts)
	if err := w.aenc.SendFrame(w.aframe); err != nil {
		return err
	}
	return w.drain(w.aenc, w.ast)
}

func (w *avMP4) close() error {
	var errs []error
	if w.headerWritten {
		if w.venc != nil && w.venc.SendFrame(nil) == nil {
			errs = append(errs, w.drain(w.venc, w.vst))
		}
		if w.aenc != nil && w.aenc.SendFrame(nil) == nil {
			errs = append(errs, w.drain(w.aenc, w.ast))
		}
		errs = append(errs, w.fc.WriteTrailer())
	}
	if w.ioc != nil {
		errs = append(errs, w.ioc.Close())
	}
	if w.fc != nil {
		w.fc.Free()
	}
	if w.venc != nil {
		w.venc.Free()
	}
	if w.aenc != nil {
		w.aenc.Free()
	}
	if w.vpic != nil {
		w.vpic.free()
	}
	if w.aframe != nil {
		w.aframe.Free()
	}
	w.pkt.Free()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// --- the sender's encoder

type avVenc struct {
	ctx *astiav.CodecContext
	pic *picFrame
	pkt *astiav.Packet
}

func openVenc(width, height, fps, bitrate, gop int) (_ *avVenc, err error) {
	quiet()
	c, err := h264Encoder()
	if err != nil {
		return nil, err
	}
	e := &avVenc{ctx: astiav.AllocCodecContext(c), pkt: astiav.AllocPacket()}
	defer func() {
		if err != nil {
			e.close()
		}
	}()
	if fps <= 0 {
		fps = 15
	}
	e.ctx.SetWidth(width &^ 1)
	e.ctx.SetHeight(height &^ 1)
	e.ctx.SetPixelFormat(astiav.PixelFormatYuv420P)
	e.ctx.SetTimeBase(astiav.NewRational(1, 90000))
	e.ctx.SetFramerate(astiav.NewRational(fps, 1))
	if bitrate <= 0 {
		bitrate = 800000
	}
	e.ctx.SetBitRate(int64(bitrate))
	if gop <= 0 {
		gop = 2 * fps
	}
	e.ctx.SetGopSize(gop)
	e.ctx.SetMaxBFrames(0)
	e.ctx.SetThreadCount(1)
	opts := encoderOptions(c, true)
	defer opts.Free()
	if err = e.ctx.Open(c, opts); err != nil {
		return nil, err
	}
	if e.pic, err = newPicFrame(e.ctx.Width(), e.ctx.Height(), false); err != nil {
		return nil, err
	}
	return e, nil
}

// send a picture at pts (1/90000); nil flushes.
func (e *avVenc) send(f *media.VideoFrame, pts int64, key bool) error {
	if f == nil {
		return e.ctx.SendFrame(nil)
	}
	if err := e.pic.set(f); err != nil {
		return err
	}
	fr := e.pic.dst
	fr.SetPts(pts)
	if key {
		fr.SetPictureType(astiav.PictureTypeI)
		fr.SetFlags(fr.Flags().Add(astiav.FrameFlagKey))
	} else {
		fr.SetPictureType(astiav.PictureTypeNone)
		fr.SetFlags(fr.Flags().Del(astiav.FrameFlagKey))
	}
	return e.ctx.SendFrame(fr)
}

// receive an access unit (copied), or nil when there is none.
func (e *avVenc) receive() (au []byte, pts int64, key bool, err error) {
	e.pkt.Unref()
	err = e.ctx.ReceivePacket(e.pkt)
	if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	au = append([]byte(nil), e.pkt.Data()...)
	return au, e.pkt.Pts(), e.pkt.Flags().Has(astiav.PacketFlagKey), nil
}

func (e *avVenc) close() {
	if e.ctx != nil {
		e.ctx.Free()
	}
	if e.pic != nil {
		e.pic.free()
	}
	e.pkt.Free()
}
