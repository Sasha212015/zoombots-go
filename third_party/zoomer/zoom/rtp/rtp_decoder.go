package rtp

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log"
	"time"

	"github.com/RealKeyboardWarrior/zoomer/zoom/crypto"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp/ext"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v3/pkg/media"
	"github.com/pion/webrtc/v3/pkg/media/samplebuilder"
)

// AudioMaxLatePackets is the audio sample builder's reorder window (1s at 20ms).
const AudioMaxLatePackets = 50

type ZoomRtpDecoder struct {
	streamType        StreamType
	sampleBuilders    map[ /*ssrc*/ uint32]*samplebuilder.SampleBuilder
	assemblers        map[ /*ssrc*/ uint32]*FrameAssembler
	decryptors        map[ /*ssrc*/ uint32]*crypto.AesGcmCrypto
	ParticipantRoster *ZoomParticipantRoster

	// Screen share: per-SSRC keyframe tracking, fed with the frame-info
	// extension of each frame (looked up by SSRC and RTP timestamp when the
	// assembler completes it).
	keyframeTrackers map[uint32]*KeyframeTracker
	frameInfos       map[frameKey]pendingInfo
}

type frameKey struct {
	ssrc, ts uint32
}

// pendingInfo is the frame-info extension of a frame still being assembled.
type pendingInfo struct {
	share *ext.RtpExtFrameInfo
	video *ext.RtpExtVideoFrame
}

// maxPendingFrameInfos bounds the frame-info entries kept for frames that
// never complete (dropped by the assembler).
const maxPendingFrameInfos = 1024

func NewZoomRtpDecoder(streamType StreamType) *ZoomRtpDecoder {
	return &ZoomRtpDecoder{
		sampleBuilders:    make(map[uint32]*samplebuilder.SampleBuilder),
		assemblers:        make(map[uint32]*FrameAssembler),
		decryptors:        make(map[uint32]*crypto.AesGcmCrypto),
		ParticipantRoster: NewParticipantRoster(),
		streamType:        streamType,
		keyframeTrackers:  make(map[uint32]*KeyframeTracker),
		frameInfos:        make(map[frameKey]pendingInfo),
	}
}

// KeyframeRequests returns the keyframe requests (screen share or camera
// video) due now, one per SSRC whose stream is missing a reference frame.
// Send each as is on the stream's receiving websocket. See KeyframeTracker.
func (parser *ZoomRtpDecoder) KeyframeRequests(now time.Time) [][]byte {
	var out [][]byte
	for _, t := range parser.keyframeTrackers {
		if msg := t.Request(now); msg != nil {
			out = append(out, msg)
		}
	}
	return out
}

// observeFrames feeds the frames an assembler completed to the SSRC's
// keyframe tracker.
func (parser *ZoomRtpDecoder) observeFrames(ssrc uint32, samples []*media.Sample) {
	t := parser.keyframeTrackers[ssrc]
	for _, s := range samples {
		k := frameKey{ssrc, s.PacketTimestamp}
		info, ok := parser.frameInfos[k]
		delete(parser.frameInfos, k)
		switch {
		case info.share != nil:
			t.ObserveFrameRef(ShareFrameRef(info.share))
		case info.video != nil:
			t.ObserveFrameRef(VideoFrameRef(info.video, hasIDR(s.Data)))
		case !ok && hasIDR(s.Data):
			t.ObserveFrameRef(FrameRef{Key: true})
		}
	}
}

// hasIDR reports whether an Annex B access unit has an IDR slice.
func hasIDR(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			if au[i+3]&0x1f == 5 {
				return true
			}
			i += 2
		}
	}
	return false
}

func (parser *ZoomRtpDecoder) getDecryptorFor(ssrc uint32) (*crypto.AesGcmCrypto, error) {
	if parser.decryptors[ssrc] == nil {
		// 1. Fetch the secretNonce for the ssrc
		secretNonce, err := parser.ParticipantRoster.GetSecretNonceForSSRC((int)(ssrc))
		if err != nil {
			return nil, fmt.Errorf("cannot decode packet for ssrc=%v", ssrc)
		}

		// 2. Fetch the shared meeting key
		sharedMeetingKey, err := parser.ParticipantRoster.GetSharedMeetingKey()
		if err != nil {
			return nil, err
		}

		// 3. Build decryptor per key type
		var keyType crypto.AesKeyType
		switch parser.streamType {
		case STREAM_TYPE_SCREENSHARE:
			keyType = crypto.KEY_TYPE_SCREENSHARE
		case STREAM_TYPE_VIDEO:
			keyType = crypto.KEY_TYPE_VIDEO
		case STREAM_TYPE_AUDIO:
			keyType = crypto.KEY_TYPE_AUDIO
		}

		log.Printf("key=%v sn=%v", hex.EncodeToString(sharedMeetingKey), hex.EncodeToString(secretNonce))
		decryptor, err := crypto.NewAesGcmCrypto(sharedMeetingKey, secretNonce, keyType)
		if err != nil {
			return nil, err
		}
		parser.decryptors[ssrc] = decryptor
	}

	return parser.decryptors[ssrc], nil
}

func (parser *ZoomRtpDecoder) getSampleBuilderFor(ssrc uint32) (*samplebuilder.SampleBuilder, error) {
	if parser.sampleBuilders[ssrc] == nil {
		decryptor, err := parser.getDecryptorFor(ssrc)
		if err != nil {
			return nil, err
		}

		// maxLate is how many packets the sample builder waits for a missing one.
		// Video frames span many packets; audio is one packet per 20ms frame, so
		// 400 would stall audio for 8s after every loss.
		maxLate := uint16(400)
		if parser.streamType == STREAM_TYPE_AUDIO {
			maxLate = AudioMaxLatePackets
		}
		// TODO: add audio support
		var depacketizer rtp.Depacketizer
		switch parser.streamType {
		case STREAM_TYPE_SCREENSHARE, STREAM_TYPE_VIDEO:
			depacketizer = newVideoDepacketizer(decryptor)
		case STREAM_TYPE_AUDIO:
			depacketizer = newAudioDepacketizer(decryptor)
		}

		// TODO: fix sample rate
		sampleRate := uint32(1)
		parser.sampleBuilders[ssrc] = samplebuilder.New(maxLate, depacketizer, sampleRate)
	}
	return parser.sampleBuilders[ssrc], nil
}

// getAssemblerFor returns the frame assembler for ssrc (video and screenshare).
func (parser *ZoomRtpDecoder) getAssemblerFor(ssrc uint32) (*FrameAssembler, error) {
	if parser.assemblers[ssrc] == nil {
		decryptor, err := parser.getDecryptorFor(ssrc)
		if err != nil {
			return nil, err
		}
		parser.assemblers[ssrc] = NewFrameAssembler(func() rtp.Depacketizer {
			return newVideoDepacketizer(decryptor)
		})
	}
	return parser.assemblers[ssrc], nil
}

// Sample is a completed frame (video: an Annex B access unit; audio: one
// Opus packet) of the stream with this SSRC.
type Sample struct {
	media.Sample
	SSRC uint32
}

// Decode takes one RTP packet and returns the samples it completes: none,
// one, or (video, when it completes several frames at once) more.
func (parser *ZoomRtpDecoder) Decode(rawPkt []byte) (samples []*Sample, err error) {
	// A malformed packet from the network must not end the process, even
	// where a parser below panics (pion/rtp before 1.8 did on some header
	// extensions).
	defer func() {
		if r := recover(); r != nil {
			samples, err = nil, fmt.Errorf("rtp: malformed packet: %v", r)
		}
	}()
	// 1. Decode the RTP packet
	rtpPacket := &rtp.Packet{}
	err = rtpPacket.Unmarshal(rawPkt)
	if err != nil {
		return nil, err
	}

	log.Printf("rtp header [M = %v] [PT type=%v] [SN seq=%v] [TS timestamp=%v] [P padding=%v size=%v] [ssrc=%v csrc=%v]", rtpPacket.Marker, rtpPacket.PayloadType, rtpPacket.SequenceNumber, rtpPacket.Timestamp, rtpPacket.Padding, rtpPacket.PaddingSize, rtpPacket.SSRC, rtpPacket.CSRC)
	log.Printf("rtp payload [PYLD size=%v data=%v]", len(rtpPacket.Payload), hex.EncodeToString(rtpPacket.Payload))

	// 2. Decode Metadata
	var metadata *ext.RtpMetadata
	switch parser.streamType {
	case STREAM_TYPE_SCREENSHARE:
		metadata, err = ext.DecodeScreenShareMetadata(rtpPacket)
	case STREAM_TYPE_VIDEO:
		metadata, err = ext.DecodeVideoMetadata(rtpPacket)
	case STREAM_TYPE_AUDIO:
		metadata, err = ext.DecodeAudioMetadata(rtpPacket)
	}
	if err != nil {
		return nil, err
	}
	if metadata == nil {
		log.Printf("metadata is nil, returning")
		return nil, nil
	}

	// 3a. Video: assemble frames by timestamp. Zoom's server leaves sequence
	// gaps between frames (layers it doesn't forward), which pion's sample
	// builder treats as loss: it stalls for up to maxLate packets and drops
	// some complete frames. Screenshare restarts its sequence numbers and
	// timestamps when the share is stopped and started, which the sample
	// builder took as old packets, dropping everything after the restart.
	if parser.streamType == STREAM_TYPE_VIDEO || parser.streamType == STREAM_TYPE_SCREENSHARE {
		assembler, err := parser.getAssemblerFor(rtpPacket.SSRC)
		if err != nil {
			return nil, err
		}
		var info pendingInfo
		var newTracker func(uint32) *KeyframeTracker
		var id uint16
		switch {
		case parser.streamType == STREAM_TYPE_SCREENSHARE && metadata.ScreenShareFrameInfo != nil:
			info, newTracker, id = pendingInfo{share: metadata.ScreenShareFrameInfo}, NewScreenShareKeyframeTracker, metadata.ScreenShareFrameInfo.CurrentFrame
		case parser.streamType == STREAM_TYPE_VIDEO && metadata.VideoFrame != nil:
			info, newTracker, id = pendingInfo{video: metadata.VideoFrame}, NewVideoKeyframeTracker, metadata.VideoFrame.CurrentFrame
		}
		if newTracker != nil {
			t := parser.keyframeTrackers[rtpPacket.SSRC]
			if t == nil {
				t = newTracker(rtpPacket.SSRC)
				parser.keyframeTrackers[rtpPacket.SSRC] = t
			}
			t.ObservePacketID(id)
			if len(parser.frameInfos) >= maxPendingFrameInfos {
				parser.frameInfos = make(map[frameKey]pendingInfo)
			}
			parser.frameInfos[frameKey{rtpPacket.SSRC, rtpPacket.Timestamp}] = info
		}
		samples := assembler.Push(rtpPacket)
		if parser.keyframeTrackers[rtpPacket.SSRC] != nil {
			parser.observeFrames(rtpPacket.SSRC, samples)
		}
		out := make([]*Sample, len(samples))
		for i, smp := range samples {
			out[i] = &Sample{Sample: *smp, SSRC: rtpPacket.SSRC}
		}
		return out, nil
	}

	// 3b. Audio: retrieve the sample builder for ssrc & codec
	sampleBuilder, err := parser.getSampleBuilderFor(rtpPacket.SSRC)
	if err != nil {
		return nil, err
	}

	// 3c. We need to rewrite the rtpPacket a bit for audio because
	// because the sample builder is always lagging one packet behind.
	// so the rtpPacket we have here != the sample we receive out.
	// This is required because the IV is stored inside an RTP extension
	// and the rtp.Depacketizer interface only passes the payload of the RTP
	// packet so we just shag it into the payload so our sample builder
	// keeps the IV and payload in sync. We can't do it after sampleBuilder.Pop().
	if len(metadata.AudioHeaderEncryptedPayload) > 0 {
		clonedRtpPacket := rtpPacket.Clone()
		clonedRtpPacket.Payload = crypto.RewriteAudioHack(metadata.AudioHeaderEncryptedPayload, clonedRtpPacket.Payload)
		rtpPacket = clonedRtpPacket
	} else if metadata.AudioHeaderInPayload {
		// The header is already in the payload; only prepend the prefix/version
		// bytes RtpEncryptedPayload expects. Take the payload from the declared
		// extension length: Zoom's extension 6 claims more bytes than the block
		// holds, which makes pion start the payload too late.
		payload, err := payloadByDeclaredExtensionLength(rawPkt)
		if err != nil {
			return nil, err
		}
		clonedRtpPacket := rtpPacket.Clone()
		clonedRtpPacket.Payload = crypto.RewriteAudioHack(nil, payload)
		rtpPacket = clonedRtpPacket
	}

	// 4. Push the RTP packet to the sampleBuilder, this re-orders the packets based
	// on the RTP Sequence, they may arrive out of order aggregates them and calls
	// the correct depacketizer (VideoDepacketizer / AudioDepacketizer).
	sampleBuilder.Push(rtpPacket)

	// 5. Pop the samples that are ready. The sample builder lags behind, so
	// they aren't this packet's, but they are this SSRC's (one builder each).
	var out []*Sample
	for smp := sampleBuilder.Pop(); smp != nil; smp = sampleBuilder.Pop() {
		out = append(out, &Sample{Sample: *smp, SSRC: rtpPacket.SSRC})
	}
	return out, nil
}

// payloadByDeclaredExtensionLength returns the RTP payload using the header
// extension length field (RFC 3550 5.3.1) rather than the parsed elements.
func payloadByDeclaredExtensionLength(raw []byte) ([]byte, error) {
	if len(raw) < 12 {
		return nil, fmt.Errorf("rtp packet too short: %v", len(raw))
	}
	offset := 12 + 4*int(raw[0]&0x0f)
	if raw[0]&0x10 != 0 {
		if len(raw) < offset+4 {
			return nil, fmt.Errorf("rtp extension header truncated")
		}
		offset += 4 + 4*int(binary.BigEndian.Uint16(raw[offset+2:offset+4]))
	}
	end := len(raw)
	if raw[0]&0x20 != 0 && end > 0 {
		end -= int(raw[end-1])
	}
	if offset > end {
		return nil, fmt.Errorf("rtp payload offset %v beyond packet end %v", offset, end)
	}
	return raw[offset:end], nil
}
