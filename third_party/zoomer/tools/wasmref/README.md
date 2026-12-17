# wasmref: Zoom's own audio WASM as a reference decoder

Replays a zoomer session capture through Zoom's Meeting SDK audio engine
(`audio.simd.wasm` + its worker glue `audio_simd.min.js`) running in a fake
worker inside Node, then compares the result with our decoder.

Zoom's SDK is proprietary and is **not committed**. `fetch-sdk.sh` downloads
the public `@zoom/meetingsdk` npm package into `sdk/` (gitignored).

```sh
# 1. one-time setup
(cd tools/wasmref && ./fetch-sdk.sh && npm install)   # fetch-sdk.sh takes an optional SDK version (default 6.10.0)

# 2. record a session from the repo root (the example reads .env from the cwd).
#    Have someone talk for ~30s, then Ctrl-C. The capture holds meeting key material: keep it private.
ZOOMER_CAPTURE=/tmp/session.jsonl go run ./examples/record-audio -url '<meeting url>'

# 3. replay through Zoom's engine and compare
node tools/wasmref/replay.mjs /tmp/session.jsonl /tmp/wasmref-out
```

Output:

- `out/zoom_ref.wav`: PCM decoded and mixed by Zoom's engine (48 kHz mono, reference).
- `out/zoom_pipe.jsonl`: RTP that Zoom's engine pipes out in decrypt-only mode (`_Enable_Pipe_OUT_RTP`).
- `out/ours.wav`: our decrypted payloads decoded as raw Opus.
- Console: how many of our plaintexts appear verbatim in Zoom's piped RTP (decryption
  check), and the aligned correlation/SNR of ours vs Zoom's PCM (decoding check).

How the engine is driven (mirrors the SDK's audio worker):

| Step | Export |
|---|---|
| create handle | `_Audio_Init(userId, meetingNumber, confId, 0, 0, true, false, true, 1)` |
| meeting key | 44-byte PDU `[0]=0x66 [4]=2 [8]=32 [12..44]=key` fed through `_Audio_Try_Analysis` |
| participant nonce (`zoomID`) | `_Add_Cooker_info(handle, userId, sn, len)` |
| media | raw websocket frames (`0x6B…`) via `_Audio_Try_Analysis(handle, 0, frame, len)` |
| PCM out | `_Get_Mixed_Audio(handle, 480, 0, 48000, 1)` every 10 ms → `frame_callback` |

`Date.now`/`performance.now` are virtualised so the jitter buffer follows the
capture timestamps instead of wall-clock time.

## Checking our Go decoder offline

Once a capture has been replayed (so `zoom_pipe.jsonl` exists), our Go decoder
can be checked against it without a meeting:

```sh
WASMREF_CAPTURE=/tmp/session.jsonl WASMREF_PIPE=/tmp/wasmref-out/zoom_pipe.jsonl \
WASMREF_OUT=/tmp/session.ours.jsonl go test ./zoom -run ZoomReference -v
node tools/wasmref/replay.mjs /tmp/session.ours.jsonl /tmp/wasmref-out   # adds the PCM comparison
```

The test fails if any decrypted payload differs from Zoom's decrypted RTP. It
skips when the env vars are unset.

## What the first real capture showed (Nov 2026, SDK 6.10.0)

- Audio RTP now uses payload type 113. The encryption header moved from
  extension 6 into the payload: `[ct len:2][iv len:1][iv:12][00][ciphertext][tag:16]`.
- Extension 6 claims 9 bytes but the extension block only holds 8 (declared
  length), so pion's parser starts the payload 5 bytes late; we use the
  declared length instead.
- Key derivation is unchanged: `HMAC-SHA256(meetingKey, zoomID || 0x01)`.
- The plaintext is Opus (TOC 0x48, SILK wideband 20 ms).
- Our decrypted payloads match Zoom's byte for byte (874/874). The PCM
  comparison is only a sanity check: Zoom's engine time-stretches and conceals
  loss, so expect related but not sample-identical audio.

## Video

```sh
ZOOMER_CAPTURE=/tmp/session-video.jsonl go run -tags nolibopusfile ./examples/record-video -url '<meeting url>'
# our H.264 from the capture (offline, same decoder as the live recorder)
WASMREF_VIDEO_CAPTURE=/tmp/session-video.jsonl WASMREF_VIDEO_OUT=/tmp/ours.h264 \
  go test -tags nolibopusfile ./zoom -run VideoFramesFromCapture -v
node tools/wasmref/video_replay.mjs /tmp/session-video.jsonl /tmp/wasmref-video /tmp/ours.h264
```

Given our `.h264`, the replay first runs a structural check that needs no
decoder: it parses SPS/PPS and each picture's `frame_num`, counts the pictures
that are decodable (no missing reference between them and the last IDR) and
compares that with the number of frames Zoom decoded. On the first capture:
before the frame assembler our stream had 23 missing references and 247
decodable pictures; after, 8 (lost before reaching us) and 550, exactly the
550 frames Zoom decoded. With ffmpeg, all 550 of Zoom's frames appear
bit-exactly, in the same order, in our decoded stream (247/550 before the fix).

`video_replay.mjs` drives `video.simd.wasm` (the single-threaded build) and
writes every frame Zoom decodes to `zoom_video.yuv` (I420, cropped) with a
per-frame index (`zoom_video_frames.jsonl`: ssrc, size, md5). With `ffmpeg` on
PATH (or `FFMPEG=/path/to/ffmpeg`) it decodes our `.h264` and reports how many
of Zoom's frames appear bit-exactly in ours. H.264 decoding is bit-exact by
spec, so a correct bitstream reproduces Zoom's pixels exactly.

Notes from the first capture:

- The SDK worker hands video RTP to the engine as `[0x02, 3 bytes][RTP]`; our
  websocket delivers `0x67` frames with RTP at offset 28, so the replay
  rewraps them. Fed raw, the engine silently ignores them.
- The single-threaded build always decodes in software
  (`frame_callback`, I420); the hardware/WebCodecs flag is ignored, so there
  is no encoded-chunk output to compare against byte for byte.
- Offline nobody answers a keyframe request, so after a broken reference
  Zoom's decoder waits for the next periodic keyframe (55 s in the first
  capture). Frames in such a stall can't be checked against Zoom.
- Video RTP sequence numbers have gaps by design: Zoom's server doesn't
  forward packets of layers we don't receive. The 28-byte `0x67` wrapper
  carries its own per-subscriber counter, which is contiguous, so nothing is
  lost between the server and us. pion's sample builder treated each gap as
  loss, stalled and dropped complete frames; video now uses
  `zoom/rtp.FrameAssembler`, which groups packets by timestamp instead.
- Payload type 110 is FEC: Reed-Solomon over GF(2^8) (polynomial 0x11d) with
  the classic Rizzo/zfec systematic Vandermonde matrix, computed over whole
  RTP packets (header + extension + payload) zero-padded to the longest one.
  FEC payload = 7-byte header `[parity index][first media seq:2][k][?][padded
  length:2]` + parity. Verified exactly on every FEC packet in the first
  capture; in that capture every FEC-protected frame arrived complete, so we
  ignore PT 110 for now.
- Keyframe requests: after a missing reference frame Zoom's video engine
  sends a 14-byte message back on the video websocket about every 250 ms
  until a keyframe arrives (`video_replay.mjs` records them, via
  `js_info_from_wcl`, in `zoom_video_sent.jsonl`):
  `[0x11][3 bytes, not set][video ssrc:u32le][0x00][frame id:u16be][0x00][0x0000]`.
  The frame ids are those of camera video's frame-info extension (id 3:
  `[flags:2][current frame:2][reference frame:2]`): the first request names
  the missing reference, repeats the newest frame, as for screen share.
  `zoom/rtp.KeyframeTracker` reproduces Zoom's first request byte for byte
  and the same number of requests on a live capture without keyframes
  (`WASMREF_VIDEO_ZOOM_SENT`); a live session where the server sent no
  keyframe on join is what made this necessary.

## Screen share: Zoom's encoder as a stream generator

`share_synth.mjs` drives Zoom's screen-share *encoder* (`sharing_simd.min.js`
+ `video.simd.wasm`) offline and writes what it sends as a zoomer capture, so
screen-share decoding can be tested without a meeting:

```sh
node tools/wasmref/share_synth.mjs /tmp/share.jsonl 150 1280x720   # also writes /tmp/share.jsonl.src.yuv
WASMREF_SHARE_CAPTURE=/tmp/share.jsonl WASMREF_SHARE_OUT=/tmp/share.h264 \
  go test -tags nolibopusfile ./zoom -run ScreenShareFramesFromCapture -v
```

The encoder accepts frames (`_Sharing_Encode` returns 0) but emits nothing
until the server has sent two messages on the sharing websocket, which the
worker passes to `_Sharing_Encode_Try_Analysis` like any other server data:

- `0x4C` share session, `[0x4C, 3 bytes][session:u32le][flag:u32le]`. The
  session is what the encoder writes into every packet's extension 7 (with
  0x4C [5, 0] the packets carry 5). Until it arrives a global flag routes
  frames to a queue that only the multi-threaded build drains. Both messages
  come on the *upload* websocket, which zoomer reads for them
  (`ZoomStreams.receiveSend`).
- `0x49` subscription, 16 bytes live: `[0x49, 3 bytes][4 bytes][mask: 3 bytes LE][1 byte][4 bytes]`.
  The wasm turns the mask into a level and passes it to the glue's
  `SubScribeUpdateSharing(e)`: -1 if the mask is 0 (then the encoder encodes
  nothing), else the highest set bit minus 16, clamped to 0-4 (bits 0-16
  give 0, bit 17 gives 1, ..., bits 20-23 give 4; found by feeding each bit).
  Other bytes change nothing. The level doesn't change the encoder's output;
  the glue uses it to pace capture (`$c`): with `e == 0` it grabs a frame every
  1000 ms instead of every 150 ms (40 ms in video-share mode). Live the server
  sent 1 (level 0) while only bots watched, then 4-6 (level 2) with Zoom's
  client watching. zoomer: `ShareSender.OnSubscription`.

Found by reading the wasm, not the JS: `wasmdis.mjs` is a small disassembler
(named imports/exports, string annotations, static caller search) and
`wasminstr.mjs` adds a trace call to every function without shifting indices,
which showed how far each frame got.

What came out (SDK 6.10.0):

- RTP PT 99, SSRC = the share id given at init, one-byte header extensions,
  marker on the last packet of a frame; on the websocket as `[0x4D, 0, 0, 0][RTP]`
  (`share_rtp_raw_data`), the framing `zoom/streams.go` already expects.
- A whole frame (several NALs with start codes) is encrypted as one blob,
  `[length:4][iv length:1][iv:12][00][ciphertext][tag:16]`, then split with FU-A;
  with encryption off the IV framing stays.
- Our Go decoder decrypts and assembles all 150 frames; AES-GCM verifies every
  frame, so the assembled bytes are exactly what Zoom's encoder produced.
- ffmpeg can't decode that H.264 (macroblock errors from the first IDR, PSNR
  ~9 dB against the source). The share SPS sets a reserved constraint bit
  (`64 01 28`; camera video has `64 00 1e`) and the wasm contains a wavefront
  (`zltCEncWppBsWriter`) and screen-content encoder (`zltCScEncoderCore`), so
  Zoom's screen share is probably not plain H.264.

What two live share captures showed (`record-screenshare` with `ZOOMER_CAPTURE`):

- The server sends a keyframe when we join mid-share (an IDR in the first
  frame, ~100 KB), and more when the sharer restarts. We used to drop all of
  them: the 4-byte length in front of the IV is one big-endian uint32, but we
  read only its low 16 bits (taking the high bytes as "prefix"/"version"), so
  every frame over 64 KiB failed GCM. Keyframes are always over 64 KiB.
- Stopping and restarting a share keeps the SSRC but restarts RTP sequence
  numbers and timestamps (here the timestamp jumped back by ~6600 s). pion's
  sample builder took that as old packets and dropped everything after it;
  screen share now uses `FrameAssembler`, which starts over on a jump back of
  more than 10 s. Result: 489/489 frames, 4 IDRs (previously 89 frames, no IDR).
- Server messages a viewer gets on the sharing socket: `0x0a` and `0x66` (the
  sharing key), `0x1f [ssrc:u32le][generation:u32le]` (share started; the
  generation goes to 2 after a restart), `0x20 [ssrc:u32le]` (share stopped),
  plus periodic `0x42` (12 bytes, ~13 s) and `0x00` (8 bytes, ~5 s, counter).
- ffmpeg reads the stream (High profile, 2380x1544) but decodes the IDRs as
  flat grey ("top block unavailable for requested intra mode" at MB 0,0);
  P-frames then add their residuals. Same as the synthetic stream, and even a
  flat grey 320x192 frame from Zoom's encoder fails at MB 0.
- Why: screen share uses Zoom's own "SC" (screen content) codec, not their
  camera H.264 codec. The wasm has `zltCScEncoderCore`/`zltCScDecoderCore`,
  `zltCParseScDecSlice`, `zltCScMbDecoder`, `zltCScEncSceneAnalyze` and
  `zltCHashSearch` next to the regular `zltCEncoderCore`/`zltCDecoderCore`.
  SPS, PPS and slice headers parse as standard H.264 (8 PPSs, CABAC,
  scaling lists, 16-bit frame_num/POC, long-term IDR + MMCO in P slices);
  the difference is in the macroblock layer. `zltCScMbDecoder` overrides most
  of `zltCMbDecoder`'s vtable and adds four methods of its own.
- The single-threaded sharing build (`sharing_simd.min.js`) only encodes. The
  SDK decodes share in the multi-threaded worker `video_share_mtsimd.min.js`
  (`_create_sharing_decode_thread`, `_signal_sharing_controller_decode_*`);
  see "Zoom's share decoder" below.
- Keyframes on join are deliberate: the encoder config has
  `SetNewAttendeeKeyPictureRequest` and `SetSubscribeChangeKeyPictureRequest`.
- Keyframe request, as Zoom's own decoder sends it on the sharing (downstream)
  websocket while it has no usable reference, about once a second (18 bytes):
  `[0x21][3 bytes, never set][ssrc:u32le][0x00][frame id:u16be][first:u8][6 zero bytes]`.
  The first request of an outage (first = 1) names the missing reference
  frame, repeats (first = 0) the newest frame received; frame ids are those of
  the frame-info extension (id 4: `[02][flags][current:2][previous:2][base:2]`,
  keyframes have the Base and Required flags). Recorded from Zoom's decoder
  with `share_replay.mjs` on a capture with its keyframes removed;
  `zoom/rtp.ScreenShareKeyframeTracker` reproduces all of them byte for byte
  (`WASMREF_SHARE_ZOOM_SENT`, below). Not yet confirmed live (the request
  should make the sharer send an IDR). The camera video request (`0x11`) has
  the same shape, so its counter is probably also a frame id.
- Keyframes on join are deliberate: the encoder config has
  `SetNewAttendeeKeyPictureRequest` and `SetSubscribeChangeKeyPictureRequest`.
- Keyframe request: the wasm builds it in f361 (table 55, glue
  `on_keyframe_request`, `_ex` variant f362): `[0x21][3 bytes never written,
  malloc garbage][id:u32le][payload]`. The payload comes from f361's
  (indirect) caller and isn't known yet. The video request (`0x11`) has the
  same shape. Zoom's single-threaded sharing build never decodes received
  share offline (packets stop after f6648; the glue wraps no decode call),
  so it doesn't emit the request either; the SDK loads `video_share_mtsimd.min.js`
  (threads) for share decoding.

## Zoom's share decoder (multi-threaded build)

`share_replay.mjs` runs Zoom's screen-share *decoder* on a capture and writes
the frames it renders, i.e. reference pixels for Zoom's screen-content codec:

```sh
node tools/wasmref/share_replay.mjs /tmp/share.jsonl /tmp/share-zoom   # real time
# zoom_share.yuv (I420, valid region), zoom_share_frames.jsonl, zoom_share_sent.jsonl
WASMREF_SHARE_CAPTURE=/tmp/share.jsonl WASMREF_SHARE_ZOOM_SENT=/tmp/share-zoom/zoom_share_sent.jsonl \
  go test -tags nolibopusfile ./zoom -run ScreenShareFramesFromCapture -v   # compares keyframe requests
```

`zoommt.mjs` loads `video_share_mtsimd.min.js` + `video.mtsimd.wasm` with
Emscripten pthreads on Node `worker_threads` (`pthread_boot.mjs` gives each
thread a fake worker scope sharing the wasm memory). The page normally sends
the shared `WebAssembly.Memory` (`WFMO` / `wasmMemory`); the harness does.
What it took to get frames out:

- Receive channels must use the stream index the packets carry in RTP header
  extension 7 (1 in the live captures). With another index the decoder
  silently drops every packet (`f3455` compares it with the channel's).
- Adding a channel makes the decode thread run `sharing_decode_channel_change`
  on the main thread synchronously (`emscripten_asm_const_int_sync_on_main_thread`).
  The glue's version needs the SDK page state and throws, which leaves the
  decode thread blocked forever; the replay stubs it. `zoommt.mjs` also drains
  the main thread's proxy mailbox itself.
- The decoder is created with `mainSession=false`, as the glue does.

`tracewasm.mjs` + `wasminstr.mjs` (hook `Set_Share_Mode`) count function
entries per thread into a SharedArrayBuffer and keep the last 256 entered,
which is how the blocked thread and the dropping check were found
(`TRACE=... AVDIR=...`, see the header of `share_replay.mjs`). The MT wasm keeps
its data in passive segments, so `wasmdis.mjs` shows no strings for it; the
single-threaded `video.simd.wasm` has the same code with strings. `wasmdis.mjs`
doesn't decode the `0xFE` (atomics) opcodes.

On the live capture it decodes everything up to the sharer's restart (2380x1544,
one frame a second while the screen is still). After a stop/restart nothing more
comes out: the SDK re-adds the receive channel when the server announces the
new share, which the replay doesn't do yet. Frames show the sharer's screen:
keep them private like the captures.

## The screen-content ("SC") bitstream

Traced bit by bit from Zoom's decoder (`bininstr.mjs`, below) and confirmed
with a patched ffmpeg. Zoom's share stream is H.264 (CABAC) with one addition:

- Before every intra `mb_type` (I slices: before `mb_type`; P slices: after
  the intra prefix bin of `mb_type`; B slices: after the intra prefix `bits == 13`)
  there is one more decision: 1 = Zoom's screen-content macroblock, 0 = a
  normal intra macroblock follows. Its context is one of three
  (`ctxInc` = left is SC + top is SC), initialised to the fixed states
  `0x44, 0x09, 0x59` ((pStateIdx << 1) | valMPS, the same for every QP and slice type).
- Everything else that is not an SC macroblock is standard: an ffmpeg that
  reads the flag decodes the live capture bit-exactly (all of Zoom's
  frames up to the first SC macroblock) and the synthetic gray, gradient,
  bar and noise streams exactly.
- An SC macroblock (mb_type 26 in I-slice numbering) is lossless palette/run
  coding of the 16x16 block, per plane (Y, then U and V at 8x8), with its own
  contexts; it writes pixels directly. In the live capture about half of the
  frames contain some. Wasm (video.simd.wasm, SDK 6.10.0): mb_type `f10981`,
  SC macroblock `f11177`, per plane `f11233` (or `f11232`), helpers
  `f11222`/`f11229`/`f11244`.

`bininstr.mjs` instruments the decoder so every CABAC decision is reported
with its context address (plus entries of a range of functions), and
`BINTRACE=<prefix>` makes the replay's pthreads write them to `<prefix>.<thread>`:

```sh
node tools/wasmref/bininstr.mjs sdk/av/video.mtsimd.wasm /tmp/avbin/video.mtsimd.wasm Set_Share_Mode 11079 2 5 10600 12400
# /tmp/avbin: symlinks to the other sdk/av files
BINTRACE=/tmp/bt/share BINBUF=1 AVDIR=/tmp/avbin node tools/wasmref/share_replay.mjs share.jsonl /tmp/out
```

Each event is an int32: >= 0 a function entry, otherwise `~(ctx << 1)` on
entering the decision function and `~((bin << 1) | 1)` when it returns.

## Sending audio: Zoom's audio encoder

`audio_encode.mjs` runs Zoom's audio *encoder* (audio.simd.wasm) as the SDK's
audio worker does with the microphone on, on a synthetic tone, and records
what it would send on the audio websocket:

```sh
node tools/wasmref/audio_encode.mjs capture.jsonl /tmp/zoom_audio_sent.jsonl 2
WASMREF_AUDIO_SENT=/tmp/zoom_audio_sent.jsonl WASMREF_AUDIO_CAPTURE=capture.jsonl \
  go test ./zoom/rtp -run AudioPacketizerMatchesZoom -v
```

- Sequence (the worker's `startAudioEncode`): `_Audio_Init` in encode mode
  with our SSRC (user id + 1); the meeting key and our own nonce through
  `_Set_Audio_Encryption_Key_Directly` / `_Add_Roster_Info_Directly` (the
  encode handle ignores the key packet `_Audio_Try_Analysis` takes);
  `_MuteUnmuteState(1)`; `_Change_Connect_Type(2)`; then every 10 ms
  `_Deliver_Recorded_Data` (480 float samples) and `_Smooth_Send_For_Qos`.
- Output comes through `audio_encode_frame_callback(ptr, len, media, handle)`
  (not `send_data`, which is the receive side's); the worker writes it to
  the websocket as is: one 21-byte `0x6c` command, then a `0x6b` packet
  every 20 ms in the same format zoomer receives (zoomer's receive path
  decodes them back to the tone).
- `zoom/rtp.AudioPacketizer` builds them: all 100 packets of a 2 s run
  byte for byte, encryption included, given Zoom's counters. Live, the
  meeting hears what `examples/send-audio` plays.

## Sending camera video: Zoom's video encoder

`video_encode.mjs` runs Zoom's camera encoder (video.simd.wasm) on a moving
test pattern and records what it would send on the video websocket:

```sh
node tools/wasmref/video_encode.mjs capture.jsonl /tmp/zv.jsonl 2 1280x720 15
WASMREF_VIDEO_SENT=/tmp/zv.jsonl WASMREF_VIDEO_CAPTURE=capture.jsonl \
  go test ./zoom/rtp -run VideoPacketizerMatchesZoom -v
```

- Sequence (the worker's encode start): `_Video_Init` with our SSRC (user id
  + 2) and sendvideo; the meeting key packet; `_Video_Set_Data_Encryption`;
  `_Video_Start_Encode(w, h, fps, 2 = I420)`; `_Video_Websocket_Speed`; then
  `_Video_Encode_YUV` per frame (planes, sizes, strides, crop, format,
  frame counter, rotation).
- The encoder encodes nothing until the server says someone subscribed:
  `[0x10][3 bytes][subscribed:u32le][subscribers:u32le][flag:u32le]`
  through `_Video_Try_Analysis` (type 142 is a five-word variant). Found by
  matching `_Video_Try_Analysis`'s handlers with
  `_Sharing_Encode_Try_Analysis`'s 0x49; the second field picks the layers
  it sends (1: 180p, 3: 360p, 4: 720p here).
- Output: `js_info_from_wcl_video_data(?, ptr, len, type, sub, ?, raw)`; the
  worker sends `[type][sub][0][0]` + the bytes: type 2 RTP, type 7 RTCP.
  Zoomer's receive path decodes the RTP back to the pattern.
- `zoom/rtp.VideoPacketizer` builds them: 115 frames / 306 packets at 180p,
  360p and 720p, byte for byte, encryption included. Zoom's encoder sends
  two temporal layers and spreads base-layer frames over a minimum number
  of packets (5 at 720p); zoomer's sender uses one layer and the MTU rule.

## Sending screen share

- `zoom/rtp.SharePacketizer` reproduces Zoom's share encoder output byte
  for byte (`zoom/rtp/testdata/share_*.jsonl`, share_synth.mjs streams with
  synthetic keys: 4 frames, 30 packets). Same frame blob and FU-A scheme as
  camera video, 994-byte payloads, extensions 1 (50 00 00), 4 (frame info),
  6 (size) and 7 (Zoom's share session, which Zoom's decoder checks).
- Zoom's share decoder reads plain H.264: an OpenH264 stream (baseline, a
  standard SPS) packetized by zoomer renders bit-exactly like any decoder's
  (14/14 frames): `WASMREF_SHARE_GEN=out.jsonl go test ./zoom/media/ffmpeg
  -run ShareStreamForZoom`, then `share_replay.mjs out.jsonl`. The
  screen-content macroblocks are only read in streams that announce them,
  so sending needs no special encoder.
