package zoom

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log"
	"math/bits"
	"sync"
	"time"

	"net/http"
	"net/url"

	"github.com/RealKeyboardWarrior/zoomer/zoom/media"
	"github.com/RealKeyboardWarrior/zoomer/zoom/rtp"
	"github.com/RealKeyboardWarrior/zoomer/zoom/streampkt"
	"github.com/gorilla/websocket"
)

const (
	PING                = 0x00
	RTP_SCREENSHARE_PKT = 0x4D
	RTP_AUDIO_PKT       = 0x6B
	RTP_VIDEO_PKT       = 0x67
	RTCP                = 0x4E
	AES_GCM_IV_VALUE    = 0x42
	// Screen share: the server announces each share session.
	SHARE_STARTED = 0x1f
	SHARE_STOPPED = 0x20
	// On the upload socket, to a sharer: [0x4c][3 bytes][session:u32le][flag:u32le]
	// gives the share session our packets carry (Zoom's encoder writes it
	// into extension 7; seen live). 0x49 is the subscription: its bytes 8-10
	// are a mask of the levels viewers want, see shareSubscriptionLevel.
	SHARE_SEND_SESSION      = 0x4c
	SHARE_SEND_SUBSCRIPTION = 0x49
)

// ZoomStreams receives one kind of media (audio, camera video or screen
// share) of a meeting and writes every frame, decrypted and reassembled but
// still encoded, as a media.Packet into its sink. See package media for
// sinks that record, decode or forward them.
type ZoomStreams struct {
	recv *websocket.Conn
	send *websocket.Conn

	session  *ZoomSession
	decoder  *rtp.ZoomRtpDecoder
	kind     media.Kind
	codec    media.Codec
	rate     int
	sink     media.PacketSink
	timeline *media.Timeline

	// captureStream tags frames in the optional session capture ("a", "v", "s").
	captureStream string

	// arrivals: when each frame's first packet arrived, by SSRC and RTP
	// timestamp. Frames leave the jitter buffer later (audio: only when the
	// next packet comes, which after silence suppression can be seconds).
	arrivals map[arrivalKey]time.Time

	// sessions: each share SSRC's current session, from Zoom's "share
	// started" messages.
	sessions map[uint32]int
	// sendSession: our own share's session, from SHARE_SEND_SESSION.
	sendSession int
	// sendLevel: what viewers of our share want (shareSubscriptionLevel),
	// -2 until the server says.
	sendLevel int

	mu          sync.Mutex
	videoSender *VideoSender
	shareSender *ShareSender
	sendMu      sync.Mutex // writes to send

	closeOnce sync.Once
	closing   chan struct{}
	done      chan struct{}
}

func createWebSocketUrl(session *ZoomSession, subType string, mode string) string {
	values := url.Values{}
	values.Set("type", subType)
	values.Set("cid", session.JoinInfo.ConID)
	values.Set("mode", mode)
	url := &url.URL{
		Scheme:   "wss",
		Host:     session.RwgInfo.Rwg,
		Path:     "/wc/media/" + session.MeetingNumber,
		RawQuery: values.Encode(),
	}
	return url.String()
}

// CreateZoomAudioStreams receives the meeting's audio: one stream per
// speaker (Zoom's client mixes them; media.Mixer does that here).
func CreateZoomAudioStreams(session *ZoomSession, sink media.PacketSink) (*ZoomStreams, error) {
	// Downstream mode 5; upstream for both screenshare and audio is 2.
	return createStreams(session, sink, "a", "5", "2", rtp.STREAM_TYPE_AUDIO, media.Audio, media.Opus, 48000)
}

// CreateZoomVideoStreams receives camera video, one stream per participant
// subscribed to (ZoomSession.VideoSubscribeRequest).
func CreateZoomVideoStreams(session *ZoomSession, sink media.PacketSink) (*ZoomStreams, error) {
	// TODO: upstream for video unverified
	return createStreams(session, sink, "v", "5", "2", rtp.STREAM_TYPE_VIDEO, media.Video, media.H264, rtp.VideoClockRate)
}

// CreateZoomScreenShareStreams receives screen share (subscribe with
// ZoomSession.SharingSubscribeRequest). Its packets are media.ZoomShare:
// decode them with zoom/media/ffmpeg.
func CreateZoomScreenShareStreams(session *ZoomSession, sink media.PacketSink) (*ZoomStreams, error) {
	return createStreams(session, sink, "s", "1", "2", rtp.STREAM_TYPE_SCREENSHARE, media.Share, media.ZoomShare, rtp.VideoClockRate)
}

func createStreams(session *ZoomSession, sink media.PacketSink, subType, downMode, upMode string, streamType rtp.StreamType, kind media.Kind, codec media.Codec, rate int) (*ZoomStreams, error) {
	if session.JoinInfo == nil {
		return nil, errors.New("Zoom session does not have valid JoinInfo")
	}
	if session.RwgInfo == nil {
		return nil, errors.New("Zoom session does not have valid RwgInfo")
	}
	if session.JoinInfo.ZoomID == "" {
		return nil, errors.New("Zoom session does not have valid ZoomID")
	}
	if sink == nil {
		return nil, errors.New("zoom: streams need a media.PacketSink")
	}

	recv, err := createWebsocket("recv", createWebSocketUrl(session, subType, downMode))
	if err != nil {
		return nil, err
	}
	send, err := createWebsocket("send", createWebSocketUrl(session, subType, upMode))
	if err != nil {
		recv.Close()
		return nil, err
	}

	final := &ZoomStreams{
		recv:     recv,
		send:     send,
		session:  session,
		decoder:  rtp.NewZoomRtpDecoder(streamType),
		kind:     kind,
		codec:    codec,
		rate:     rate,
		sink:     sink,
		timeline: session.Timeline(),

		captureStream: subType,
		closing:       make(chan struct{}),
		arrivals:      map[arrivalKey]time.Time{},
		sessions:      map[uint32]int{},
		sendLevel:     -2,
		done:          make(chan struct{}),
	}
	captureSession(session)

	go final.receive()
	go final.receiveSend()

	return final, nil
}

func createWebsocket(name string, websocketUrl string) (*websocket.Conn, error) {
	log.Printf("CreateZoomStreams: dialing url= %v", websocketUrl)
	dialer := websocket.Dialer{
		EnableCompression: true,
	}

	websocketHeaders := http.Header{}
	websocketHeaders.Set("Accept-Language", "en-US,en;q=0.9")
	websocketHeaders.Set("Cache-Control", "no-cache")
	websocketHeaders.Set("Origin", "https://zoom.us")
	websocketHeaders.Set("Pragma", "no-cache")
	websocketHeaders.Set("User-Agent", userAgent)

	connection, _, err := dialer.Dial(websocketUrl, websocketHeaders)
	if err != nil {
		return nil, err
	}

	log.Printf("Dialed : %v", websocketUrl)

	return connection, nil
}

// Close stops receiving and waits until the last packet has been written to
// the sink. It doesn't close the sink: close it afterwards (several streams
// may share one).
func (streams *ZoomStreams) Close() error {
	streams.closeOnce.Do(func() {
		close(streams.closing)
		streams.recv.Close()
		streams.send.Close()
	})
	<-streams.done
	return nil
}

// Done is closed when the streams stop receiving (Close, or the connection ended).
func (streams *ZoomStreams) Done() <-chan struct{} { return streams.done }

func (streams *ZoomStreams) receive() {
	defer close(streams.done)
	connection := streams.recv

	closeHandler := func(i int, msg string) error {
		log.Printf("Closing : %v %v", i, msg)
		return nil
	}
	connection.SetCloseHandler(closeHandler)

	decoder := streams.decoder

	for {
		messageType, p, err := connection.ReadMessage()
		if err != nil {
			select {
			case <-streams.closing:
			default:
				log.Printf("%v streams: receive ended: %v", streams.kind, err)
			}
			return
		}
		if len(p) == 0 {
			continue
		}
		captureFrame(streams.captureStream, p)
		now := time.Now()

		switch {
		case p[0] == PING:
			if err := connection.WriteMessage(websocket.BinaryMessage, p); err != nil {
				log.Printf("%v streams: pong failed: %v", streams.kind, err)
				return
			}
		case p[0] == RTP_AUDIO_PKT:
			zoomPkt := &streampkt.ZoomAudioPkt{}
			if err := zoomPkt.Unmarshal(p); err != nil {
				log.Printf("audio: bad packet: %v", err)
				continue
			}
			streams.arrived(zoomPkt.Rtp, now)
			// Decode errors are logged, not fatal: one packet we can't handle
			// shouldn't end the session (or the capture used by tools/wasmref).
			samples, err := decoder.Decode(zoomPkt.Rtp)
			if err != nil {
				log.Printf("audio: decode failed: %v", err)
				continue
			}
			streams.write(samples, now)
		case p[0] == RTP_SCREENSHARE_PKT || p[0] == RTP_VIDEO_PKT:
			start := 4
			if p[0] == RTP_VIDEO_PKT {
				start = 28
			}
			streams.arrived(p[start:], now)
			samples, err := decoder.Decode(p[start:])
			if err != nil {
				log.Printf("video: decode failed: %v", err)
				continue
			}
			streams.write(samples, now)
			// Ask the sender for a keyframe while we lack a reference, on
			// this (downstream) socket as Zoom's decoders do.
			{
				for _, req := range decoder.KeyframeRequests(now) {
					log.Printf("%v: requesting keyframe %x", streams.kind, req)
					captureSent(streams.captureStream, req)
					if err := connection.WriteMessage(websocket.BinaryMessage, req); err != nil {
						log.Printf("%v: keyframe request failed: %v", streams.kind, err)
					}
				}
			}
		case p[0] == RTCP:
			if _, err := rtp.RtcpProcess(p[4:]); err != nil {
				log.Printf("rtcp: process failed: %v", err)
			}
		case streams.kind == media.Video && streams.videoControl(p, false):
		case streams.kind == media.Share && streams.shareControl(p):
		case streams.kind == media.Share && (p[0] == SHARE_STARTED || p[0] == SHARE_STOPPED):
			streams.shareMessage(p)
		case p[0] == AES_GCM_IV_VALUE:
		default:
			log.Printf("name=receive type=%v len=%v payload=%v", messageType, len(p), hex.EncodeToString(p))
		}
	}
}

// receiveSend reads the upload socket: the server's pings and what it tells
// a sender (our share's session, whether anyone watches, keyframe requests).
func (streams *ZoomStreams) receiveSend() {
	seen := map[byte]bool{} // other types are logged once each (audio gets ~5 0x6c/s)
	var subscription string
	for {
		_, p, err := streams.send.ReadMessage()
		if err != nil {
			return // closed with the streams, or the receive side reports it
		}
		if len(p) == 0 {
			continue
		}
		captureFrame(streams.captureStream+"_up", p)
		switch {
		case p[0] == PING:
			if err := streams.writeSend(p); err != nil {
				log.Printf("%v streams: upload pong failed: %v", streams.kind, err)
				return
			}
		case p[0] == SHARE_SEND_SESSION && len(p) >= 8:
			n := int(binary.LittleEndian.Uint32(p[4:8]))
			streams.mu.Lock()
			streams.sendSession = n
			streams.mu.Unlock()
			log.Printf("%v: our share is session %d", streams.kind, n)
		case p[0] == SHARE_SEND_SUBSCRIPTION:
			// about once a second; acted on when it changes
			if h := hex.EncodeToString(p); h != subscription {
				subscription = h
				streams.subscriptionChanged(shareSubscriptionLevel(p))
			}
		case streams.kind == media.Video && streams.videoControl(p, true):
		case streams.kind == media.Share && streams.shareControl(p):
		case p[0] == AES_GCM_IV_VALUE:
		default:
			if !seen[p[0]] {
				seen[p[0]] = true
				log.Printf("%v upload: type=%#x len=%v payload=%v (logged once)", streams.kind, p[0], len(p), hex.EncodeToString(p[:min(len(p), 64)]))
			}
		}
	}
}

// shareSubscriptionLevel reads [0x49][3][4 bytes][mask: 3 bytes, LE][...]:
// -1 if no one subscribes to our share, else the highest level viewers
// want, 0-4. Found by feeding Zoom's share encoder (tools/wasmref) each bit:
// bits 0-16 give 0, bit 17 gives 1, ..., bits 20-23 give 4; bytes 4-7, 11
// and 12-15 change nothing. Zoom's sharer sends nothing at -1, captures 1
// frame a second at 0, and a frame every 150 ms (about 6.7 fps) above.
// Live: 1 (level 0) while only bots watched, then 4-6 (level 2) with Zoom's
// own client watching.
func shareSubscriptionLevel(p []byte) int {
	if len(p) < 11 {
		return -1
	}
	mask := uint32(p[8]) | uint32(p[9])<<8 | uint32(p[10])<<16
	if mask == 0 {
		return -1
	}
	level := bits.Len32(mask) - 1 - 16
	if level < 0 {
		return 0
	}
	if level > 4 {
		return 4
	}
	return level
}

func (streams *ZoomStreams) subscriptionChanged(level int) {
	streams.mu.Lock()
	streams.sendLevel = level
	s := streams.shareSender
	streams.mu.Unlock()
	log.Printf("%v: viewers want level %d of our share (-1: no one, 0: 1 fps is enough)", streams.kind, level)
	if s != nil {
		if f := s.OnSubscription; f != nil {
			f(level)
		}
	}
}

// ownShareSession: the session of our own share (the server's
// SHARE_SEND_SESSION, else its "share started" for our SSRC), 0 if unknown.
func (streams *ZoomStreams) ownShareSession(ssrc uint32) int {
	streams.mu.Lock()
	defer streams.mu.Unlock()
	if streams.sendSession > 0 {
		return streams.sendSession
	}
	return streams.sessions[ssrc]
}

// shareMessage reads the server's share announcements:
// [0x1f][3 bytes][ssrc:u32le][session:u32le]... when a share starts (Zoom
// numbers the shares of a meeting; it arrives before the share's packets)
// and [0x20][3 bytes][ssrc:u32le] when it stops.
func (streams *ZoomStreams) shareMessage(p []byte) {
	switch {
	case p[0] == SHARE_STARTED && len(p) >= 12:
		ssrc := binary.LittleEndian.Uint32(p[4:8])
		n := int(binary.LittleEndian.Uint32(p[8:12]))
		streams.mu.Lock()
		streams.sessions[ssrc] = n
		streams.mu.Unlock()
		log.Printf("share %#x: session %d started", ssrc, n)
	case p[0] == SHARE_STOPPED && len(p) >= 8:
		ssrc := binary.LittleEndian.Uint32(p[4:8])
		log.Printf("share %#x: session %d stopped", ssrc, streams.shareSession(ssrc))
	}
}

func (streams *ZoomStreams) shareSession(ssrc uint32) int {
	streams.mu.Lock()
	defer streams.mu.Unlock()
	return streams.sessions[ssrc]
}

type arrivalKey struct{ ssrc, ts uint32 }

// arrived notes when the first packet of a frame (an RTP packet's SSRC and
// timestamp) arrived.
func (streams *ZoomStreams) arrived(rtpPkt []byte, now time.Time) {
	if len(rtpPkt) < 12 {
		return
	}
	k := arrivalKey{binary.BigEndian.Uint32(rtpPkt[8:12]), binary.BigEndian.Uint32(rtpPkt[4:8])}
	if _, ok := streams.arrivals[k]; ok {
		return
	}
	if len(streams.arrivals) >= 4096 {
		streams.arrivals = map[arrivalKey]time.Time{}
	}
	streams.arrivals[k] = now
}

// write hands completed frames to the sink as packets.
func (streams *ZoomStreams) write(samples []*rtp.Sample, now time.Time) {
	for _, s := range samples {
		k := arrivalKey{s.SSRC, s.PacketTimestamp}
		arrival, ok := streams.arrivals[k]
		if !ok {
			arrival = now
		}
		delete(streams.arrivals, k)
		pkt := &media.Packet{
			Source:       media.Source{Kind: streams.kind, SSRC: s.SSRC, UserID: media.UserIDFromSSRC(s.SSRC)},
			Codec:        streams.codec,
			Data:         s.Data,
			PTS:          streams.timeline.PTS(s.SSRC, s.PacketTimestamp, streams.rate, arrival),
			RTPTimestamp: s.PacketTimestamp,
			Arrival:      arrival,
			Dropped:      int(s.PrevDroppedPackets),
			Session:      streams.shareSession(s.SSRC),
		}
		if streams.codec != media.Opus {
			pkt.Keyframe = hasIDR(s.Data)
		}
		if err := streams.sink.WritePacket(pkt); err != nil {
			log.Printf("%v %v: sink: %v", streams.kind, pkt.Source, err)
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

func (streams *ZoomStreams) SetSharedMeetingKey(encryptionKey string) error {
	sharedMeetingKey, err := ZoomEscapedBase64Decode(encryptionKey)
	if err != nil {
		return err
	}

	captureMeetingKey(sharedMeetingKey)
	streams.decoder.ParticipantRoster.SetSharedMeetingKey(sharedMeetingKey)
	return nil
}

func (streams *ZoomStreams) AddParticipant(userId int, zoomId string) error {
	secretNonce, err := ZoomEscapedBase64Decode(zoomId)
	if err != nil {
		return err
	}

	captureParticipant(userId, secretNonce)
	streams.decoder.ParticipantRoster.AddParticipant(userId, secretNonce)
	return nil
}

func (streams *ZoomStreams) AddSsrcForParticipant(userId int, ssrc int) error {
	return streams.decoder.ParticipantRoster.AddSsrcForParticipant(userId, ssrc)
}
