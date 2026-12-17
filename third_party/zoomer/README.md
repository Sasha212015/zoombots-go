# zoomer

A Go library for bots that join Zoom meetings as participants. They can chat
and react to the meeting, hear and see everyone, record audio, camera video
and screen shares, and speak, show video and share a screen themselves.

Zoom's official APIs schedule meetings and manage accounts, but they don't
let a program take part in a meeting
([in-meeting bots](https://devforum.zoom.us/t/in-meeting-chat-api/39948/4)).
zoomer does, by speaking the protocol of Zoom's Web SDK.

> zoomer is not an approved or official Zoom SDK. It is a research project
> only.

## What works

| | Receive | Record | Send |
|---|---|---|---|
| **Audio** | One Opus stream per speaker, decrypted and decoded | Everyone mixed into WAV or MP4, or each speaker as Ogg Opus | A WAV file or any PCM as the bot's microphone |
| **Camera video** | H.264, decoded bit-exactly like Zoom's own decoder | One MP4 per participant (camera and voice) | Any picture source as the bot's camera, tested up to 2560x1440 |
| **Screen share** | Zoom's own screen-share codec, decoded bit-exactly | One MP4 per share session, with the meeting's audio | Any picture source as the bot's screen share |

The packets zoomer sends are byte-for-byte what Zoom's own Web SDK engines
send for the same input (checked against them, see
[Development](#development)), and all three have been sent in live meetings.

Besides media, a bot can read and send chat, follow the participant list,
rename itself, raise hands, manage breakout rooms and, as host, change
meeting settings (see [Meeting messages](#meeting-messages)).

## Requirements

- **Go 1.21** or newer.
- **Zoom Meeting SDK credentials.** zoomer joins the way the Web SDK does,
  which, unlike a regular web join, isn't captcha-gated. Create a Meeting
  SDK app on the [Zoom App Marketplace](https://marketplace.zoom.us/develop/create)
  (it needn't be published) and take its key and secret.
- **For media only**, depending on the packages you use:
  - `zoom/media/ffmpeg` (decoding, MP4, H.264 encoding): FFmpeg 9.x with its
    development files and pkg-config, through
    [go-astiav](https://github.com/asticode/go-astiav). On macOS:
    `brew install ffmpeg pkgconf`. On Linux: `libavcodec-dev
    libavformat-dev libavdevice-dev libavfilter-dev libswscale-dev
    libswresample-dev pkg-config`, if your distribution's packages are
    FFmpeg 9 (many still ship older ones; go-astiav supports one FFmpeg major
    version at a time).
  - `zoom/media/libopus` (Opus with packet-loss concealment, and the Opus
    encoder for sending audio): libopus and pkg-config, and building with
    `-tags nolibopusfile`.

  Everything else, including joining meetings, chat, receiving packets and
  converting the screen share, is pure Go and builds with `CGO_ENABLED=0`.

## Quick start

Put the credentials in a `.env` file in the directory you run from (it's
gitignored):

```sh
ZOOM_API_KEY=your-sdk-key
ZOOM_API_SECRET=your-sdk-secret
ZOOM_NAME=zoomer               # the bot's display name
ZOOM_HWID=4f3c8d2e-...         # any UUID; give each bot its own
```

Then run one of the examples with a meeting's invite link (the `pwd`
parameter is used as the passcode):

```sh
go run -tags nolibopusfile ./examples/record-screenshare -url 'https://us05web.zoom.us/j/123456789?pwd=...'
```

| Example | What it does | Needs |
|---|---|---|
| `raise-hands` | Logs who raises and lowers a hand | nothing |
| `record-audio` | Records everyone mixed into a WAV, and each speaker as Ogg Opus | libopus |
| `record-video` | Records each participant's camera and voice into `<user id>.mp4` | FFmpeg |
| `record-screenshare` | Records each share session into an MP4, with the meeting's audio | FFmpeg |
| `send-audio` | Plays a WAV file (`-wav`, `-loop`), or chimes, as the bot's microphone | libopus |
| `send-video` | Shows a test pattern as the bot's camera (`-size`, `-fps`, `-bitrate`) | FFmpeg |
| `send-screenshare` | Shares a test pattern as the bot's screen (`-size`, `-fps`, `-bitrate`) | FFmpeg |

The examples log to the terminal and to a timestamped `.log` file in the
current directory. Those logs include meeting traffic, so keep them
private. Sharing a screen only works if the meeting lets participants
share.

## Using the library

### Joining and reacting to the meeting

A session joins with the meeting number and passcode, then calls your
handler for every message the meeting sends:

```go
info, err := zoom.ParseZoomMeetingUrl(meetingURL)
session, err := zoom.NewZoomSession(info.MeetingNumber, info.MeetingPassword,
	"zoomer", hardwareID, "", zoom.ZOOM_SDK_API_TYPE, sdkKey, sdkSecret)

err = session.MakeWebsocketConnection(func(session *zoom.ZoomSession, message zoom.Message) error {
	switch m := message.(type) {
	case *zoom.ConferenceRosterIndication:
		for _, person := range m.Update {
			if person.BRaiseHand != nil && *person.BRaiseHand {
				log.Printf("%s raised their hand", person.Dn2)
			}
		}
	case *zoom.ConferenceChatIndication:
		// a chat message
	}
	return nil
})
```

Requests are methods on the session: `session.SendChatMessage(...)`,
`session.RenameMe(...)`, `session.SetVideoMuted(false)` (camera on) and so
on.

### Receiving media

Audio, camera video and screen share each arrive on their own streams:
`zoom.CreateZoomAudioStreams`, `CreateZoomVideoStreams` and
`CreateZoomScreenShareStreams`. They write every frame they receive,
decrypted but still encoded, as a `media.Packet` into a `media.PacketSink`.
To decrypt, the streams need the meeting's key and each participant's
nonce, which come in meeting messages; `examples/internal/meeting.Streams`
wires that up and is a good starting point.

Sinks compose:

```go
// everyone's camera and voice, one MP4 per participant
perUser := media.PerUser(func(userID int) (media.PacketSink, error) {
	mp4 := ffmpeg.NewMP4(fmt.Sprintf("%d.mp4", userID), ffmpeg.MP4Options{})
	return ffmpeg.NewDecoder(mp4, mp4), nil
})
zoom.CreateZoomVideoStreams(session, perUser)
zoom.CreateZoomAudioStreams(session, perUser)

// decoded screen-share pictures into your own code
zoom.CreateZoomScreenShareStreams(session, ffmpeg.NewDecoder(
	media.VideoFunc(func(f *media.VideoFrame) error { /* f.Y, f.U, f.V: I420 */ return nil }), nil))

// the meeting's audio mixed into a WAV, plus each speaker's raw Opus
zoom.CreateZoomAudioStreams(session, media.Tee(
	ffmpeg.NewDecoder(nil, media.NewMixer(wav)),
	media.PerSource(func(s media.Source) (media.PacketSink, error) { return raw.NewOggOpus(...) })))
```

- **Timing:** all timestamps of a session are on one timeline
  (`ZoomSession.Timeline`), so audio and video from different streams line
  up. Close the streams before the sinks.
- **Share sessions:** screen-share packets carry Zoom's share session
  (`Packet.Session`), which goes up each time someone starts sharing.
  `media.PerSession` opens a sink per session; return the same sink from it
  to keep one file instead.
- **Your own processing:** `media.VideoFunc`, `AudioFunc` and `PacketFunc`
  turn a function into a sink, at whichever stage you want: packets,
  decoded pictures or PCM.

### Sending media

Each stream has a sender, a `media.PacketSink` for encoded packets:

```go
// microphone: PCM -> Opus -> the meeting
voice, _ := audioStreams.AudioSender()
mic, _ := libopus.NewEncoder(voice)

// camera: pictures -> H.264 -> the meeting (then session.SetVideoMuted(false))
video, _ := videoStreams.VideoSender()
camera := ffmpeg.NewH264Encoder(video, ffmpeg.H264Options{FPS: 15, Bitrate: 2000000})
video.OnKeyframeRequest = camera.RequestKeyframe

// screen share: session.SetShareStatus(true, false), then, with the SSRC
// from zoom.SharingAssignedSendingSsrcResponse:
share, _ := shareStreams.ShareSender(ssrc)
screen := ffmpeg.NewH264Encoder(share, ffmpeg.H264Options{FPS: 15, Bitrate: 2000000})
share.OnKeyframeRequest = screen.RequestKeyframe
```

Write `media.AudioFrame`s (48 kHz) to the Opus encoder and
`media.VideoFrame`s (I420) to the H.264 encoders. The `send-*` examples
show the whole flow.

### Packages

| Package | Builds with | Contents |
|---|---|---|
| `zoom` | pure Go | Sessions, meeting messages and requests, media streams and senders |
| `zoom/media` | pure Go | `Packet`, `VideoFrame`, `AudioFrame`, the sink interfaces; `Tee`, `PerSource`, `PerUser`, `PerSession`, `Kinds`; `Mixer`, `AudioSwitch`, `WAV`, `Timeline` |
| `zoom/media/raw` | pure Go | `H264File`, `OggOpus`: streams written as received |
| `zoom/media/h264sc` | pure Go | Zoom's screen share converted to standard H.264 |
| `zoom/media/ffmpeg` | cgo, FFmpeg 9 | `Decoder` (H.264, screen share, Opus), `MP4` (H.264 + AAC), `H264Encoder` (libopenh264 or libx264) |
| `zoom/media/libopus` | cgo, libopus | Opus `Decoder` with packet-loss concealment, `Encoder` |
| `zoom/rtp`, `zoom/crypto` | pure Go | Zoom's RTP format and encryption, both directions |

### Zoom's screen-share codec

Zoom's share encoder writes H.264 with an extension of its own: lossless
"screen-content" macroblocks for text and UI, coded as palettes and runs.
No standard decoder reads them. `h264sc.PacketConverter` turns share
packets into standard H.264 in pure Go without decoding the video: it
re-encodes each slice's entropy coding and stores each screen-content
macroblock as I_PCM (raw pixels). The result decodes to the same pictures,
bit for bit, in any H.264 decoder, and `ffmpeg.NewDecoder` uses it for
screen share.

Conversion takes about 2 ms per frame on one core. The stream grows where
Zoom used screen-content coding: 1.1 to 1.7 times on real shares, up to 13
times on a full page of text. `tools/ffmpeg-zoom` documents the format, as
a patch to FFmpeg's decoder.

## Meeting messages

The main protocol is JSON over a websocket. Each message has an event
number (`evt`), a sequence number (`seq`) and a body:

```
{"body":{"bCanUnmuteVideo":true},"evt":7938,"seq":44}
{"body":{"add":null,"remove":null,"update":[{"caps":5,"id":16785408,"muted":true}]},"evt":7937,"seq":63}
```

`zoom/consts.go` lists the event numbers, taken from the Web SDK's code,
and names the struct for each one it decodes (in `zoom/message_types.go`).
Audio, video and screen share use separate websockets carrying encrypted
RTP (AES-GCM).

| What | Direction | Message | Function / struct | Host only | Tested |
|---|---|---|---|---|---|
| Send a chat message | send | `WS_CONF_CHAT_REQ` | `SendChatMessage` | no | yes |
| Join the audio channel | send | `WS_AUDIO_VOIP_JOIN_CHANNEL_REQ` | `JoinAudioVoipChannel` | no | yes |
| Turn the camera on or off | send | `WS_VIDEO_MUTE_VIDEO_REQ` | `SetVideoMuted` | no | yes |
| Start or stop sharing | send | `WS_CONF_SET_SHARE_STATUS_REQ` | `SetShareStatus` | depends on settings | yes |
| Mute or unmute the microphone | send | `WS_AUDIO_MUTE_REQ` | `SetAudioMuted` | no | yes |
| Rename yourself | send | `WS_CONF_RENAME_REQ` | `RenameMe` | depends on settings | yes |
| Rename others | send | `WS_CONF_RENAME_REQ` | `RenameById` | yes | no |
| Ask everyone to mute | send | `WS_AUDIO_MUTEALL_REQ` | `RequestAllMute` | yes | no |
| Mute on entry | send | `WS_CONF_SET_MUTE_UPON_ENTRY_REQ` | `SetMuteUponEntry` | yes | no |
| Allow unmuting audio | send | `WS_CONF_ALLOW_UNMUTE_AUDIO_REQ` | `SetAllowUnmuteAudio` | yes | no |
| Allow unmuting video | send | `WS_CONF_ALLOW_UNMUTE_VIDEO_REQ` | `SetAllowUnmuteVideo` | yes | no |
| Allow renaming | send | `WS_CONF_ALLOW_PARTICIPANT_RENAME_REQ` | `SetAllowParticipantRename` | yes | no |
| Chat restrictions | send | `WS_CONF_CHAT_PRIVILEDGE_REQ` | `SetChatLevel` | yes | yes |
| Lock screen sharing | send | `WS_CONF_LOCK_SHARE_REQ` | `SetShareLockedStatus` | yes | no |
| End the meeting | send | `WS_CONF_END_REQ` | `EndMeeting` | yes | no |
| Breakout room join token | send | `WS_CONF_BO_JOIN_REQ` | `RequestBreakoutRoomJoinToken` | no | yes |
| Breakout room broadcast | send | `WS_CONF_BO_BROADCAST_REQ` | `BreakoutRoomBroadcast` | yes | no |
| Breakout room creation token | send | `WS_CONF_BO_TOKEN_BATCH_REQ` | `RequestBreakoutRoomToken` | yes | yes |
| Create a breakout room | send | `WS_CONF_BO_START_REQ` | `CreateBreakoutRoom` | yes | no |
| Join information (user ID and more) | receive | `WS_CONF_JOIN_RES` | `JoinConferenceResponse` | | yes |
| Breakout room creation token | receive | `WS_CONF_BO_TOKEN_RES` | `ConferenceBreakoutRoomTokenResponse` | | yes |
| Breakout room join | receive | `WS_CONF_BO_JOIN_RES` | `ConferenceBreakoutRoomJoinResponse` | | yes |
| Avatar permission changed | receive | `WS_CONF_AVATAR_PERMISSION_CHANGED` | `ConferenceAvatarPermissionChanged` | | yes |
| Participants (joins, leaves, renames, mute, hands) | receive | `WS_CONF_ROSTER_INDICATION` | `ConferenceRosterIndication` | | yes |
| Meeting settings (sharing allowed, locked, ...) | receive | `WS_CONF_ATTRIBUTE_INDICATION` | `ConferenceAttributeIndication` | | yes |
| Host changed | receive | `WS_CONF_HOST_CHANGE_INDICATION` | `ConferenceHostChangeIndication` | | yes |
| Co-host changed | receive | `WS_CONF_COHOST_CHANGE_INDICATION` | `ConferenceCohostChangeIndication` | | yes |
| Waiting room ("hold") | receive | `WS_CONF_HOLD_CHANGE_INDICATION` | `ConferenceHoldChangeIndication` | | yes |
| Chat message | receive | `WS_CONF_CHAT_INDICATION` | `ConferenceChatIndication` | | yes |
| Meeting options (waiting room, breakout rooms) | receive | `WS_CONF_OPTION_INDICATION` | `ConferenceOptionIndication` | | yes |
| Local recording | receive | `WS_CONF_LOCAL_RECORD_INDICATION` | `ConferenceLocalRecordIndication` | | yes |
| Breakout room command (join a room, broadcasts) | receive | `WS_CONF_BO_COMMAND_INDICATION` | `ConferenceBreakoutRoomCommandIndication` | | yes |
| Breakout room settings and rooms | receive | `WS_CONF_BO_ATTRIBUTE_INDICATION` | `ConferenceBreakoutRoomAttributeIndication` | | yes |
| Data centre region | receive | `WS_CONF_DC_REGION_INDICATION` | `ConferenceDCRegionIndication` | | yes |
| Audio ASN | receive | `WS_AUDIO_ASN_INDICATION` | `AudioAsnIndication` | | yes |
| Audio SSRCs | receive | `WS_AUDIO_SSRC_INDICATION` | `AudioSSRCIndication` | | yes |
| Someone turned on video | receive | `WS_VIDEO_ACTIVE_INDICATION` | `VideoActiveIndication` | | yes |
| Video SSRCs | receive | `WS_VIDEO_SSRC_INDICATION` | `SSRCIndication` | | yes |
| Someone is sharing | receive | `WS_SHARING_STATUS_INDICATION` | `SharingStatusIndication` | | yes |

Other messages are easy to add. To send one, copy a request in
`zoom/requests.go` and change the struct and event. To receive one, define
its struct in `zoom/message_types.go` and map its event to it in
`GetMessageBody` (`zoom/message.go`).

## Development

```sh
go test -tags nolibopusfile ./...
```

The tests check the media formats against recordings of Zoom's own
engines, byte for byte, using synthetic keys that are committed as test
data. Some checks need things that can't be committed, and only run when
their environment variables point at them:

- **`tools/wasmref`** runs the audio, video and share engines of Zoom's Web
  SDK (WebAssembly) in Node, to decode captures and to record what Zoom
  sends. Zoom's SDK is proprietary, so it isn't committed: `fetch-sdk.sh`
  downloads the public npm package. Its README covers each harness.
- **`ZOOMER_CAPTURE=file.jsonl`** makes zoomer record a session for those
  harnesses: the media websockets, the meeting key and the participants'
  nonces. A capture holds the meeting's key material; keep it private.
- **`tools/ffmpeg-zoom`** is the screen-share decoder as an FFmpeg patch:
  the reference `h264sc` is checked against
  (`TestShareStreamsMatchReference` in `zoom/media/ffmpeg`).

## Known limitations

- zoomer logs a lot, for debugging: every meeting message in full,
  including the one carrying the meeting's encryption key. Treat logs like
  a capture and keep them private.

## License

MIT, see [LICENSE](LICENSE).
