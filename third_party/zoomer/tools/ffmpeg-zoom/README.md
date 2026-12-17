# ffmpeg for Zoom's screen share

zoomer itself doesn't need this any more: `zoom/media/h264sc` converts the
share to standard H.264 in pure Go, and `zoom/media/ffmpeg` uses the
system's FFmpeg. The patch stays as the reference decoder the converter is
checked against, and for playing raw share captures.

Zoom's screen share is H.264 (CABAC) with Zoom's own screen-content ("SC")
macroblock added. `h264-zoom-screen-content.patch` (against FFmpeg n9.0.2)
teaches ffmpeg's H.264 decoder both.

`./build.sh` builds static OpenH264 (v2.6.0, BSD) and the patched FFmpeg
(libavcodec with the H.264 and Opus decoders and the AAC and OpenH264
encoders, libavformat, libswscale, libswresample, libavutil, and an `ffmpeg`
CLI) into `tools/ffmpeg-zoom/prefix`. It needs git, make, a C/C++ compiler
and pkg-config, and takes a few minutes. Then:

- `zoom/media/ffmpeg` (cgo) links it: `Decoder` (camera video, screen
  share, Opus into frames) and `MP4` (frames into plain H.264 + AAC MP4,
  fragmented so it stays playable if zoomer stops without closing it). See
  `zoom/media` for the rest of the pipeline.
- The CLI converts a raw recording; the screen-content macroblocks are off
  unless asked for (plain H.264 has no such flag), and a raw stream has no
  timestamps, so give a rate:
  `tools/ffmpeg-zoom/prefix/bin/ffmpeg -zoom_screen_content 1 -r 3 -i share.h264 -c:v libopenh264 -b:v 2M share.mp4`

Only packages that import `zoom/media/ffmpeg` need the build; `zoom` and
`zoom/media` don't.

Checked against Zoom's own decoder (`tools/wasmref/share_replay.mjs`): all 94
frames it rendered from a live capture (2380x1544, ~1200 SC macroblocks)
and the synthetic streams are bit-exact (`go test ./zoom/media/ffmpeg`,
with `ZOOMER_SHARE_H264`/`ZOOMER_SHARE_ZOOM_YUV` for a capture), and the
whole 489-frame capture decodes without errors.

OpenH264 built from source isn't covered by Cisco's H.264 patent license
(that covers Cisco's own binaries only).

## The bitstream

Transcribed from Zoom's web SDK 6.10.0 (`video.simd.wasm`; function numbers
below), found with the CABAC bin tracer in `tools/wasmref` (`bininstr.mjs`).

**SC flag (f10981).** One decision in front of every intra `mb_type` (I: before
`mb_type`; P: after the intra prefix bin; B: after the intra prefix
`bits == 13`). Context: 3 states, `ctxInc` = left is SC + top is SC (same
slice), initialised to `0x44 0x09 0x59` ((pStateIdx << 1) | valMPS, any QP).
1 = SC macroblock, which has no other macroblock syntax.

**To its neighbours** an SC macroblock is an intra macroblock that is not
I_NxN (like I_PCM for `mb_type` contexts), with cbp 0, no coefficients and
chroma prediction mode 0. Unlike I_PCM, the previous `mb_qp_delta` carries
over it. It is reconstructed like I_PCM (pixels as decoded; QP 0 for
deblocking).

**SC macroblock (f11177, f11233).** Y (16x16), then U and V (8x8), each coded
losslessly with 38 contexts of their own, reset at every slice to
`1d 59 71 10 59 08 31 29 61 30 39 30 40 20 21 08 08 20 0e 00 0f 0f 0f 0f 11 0f 0f 09 0f 09 08 7c 07 39 04 04 04 04`.
Every plane keeps state that the next SC macroblock uses when it is the left
neighbour ("N" below):

- direction: `1` rows, `01` columns, `00` 2-D (ctx 0/1, then 2);
- for rows/columns, a mask of the lines coded as a whole (ctx 3/4: all of
  them; else one bin per line, ctx 5/6, predicted from N's row mask), then
  flags B (ctx 7/8), A (9/10, if B) and C (11/12, if B and not A), each with
  N's flag as context: A fills each line with its neighbour pixel (or one raw
  colour); C one colour for all (raw, or neighbour pixel + signed Exp-Golomb);
  B alone one colour per line, otherwise a colour and a gradient per line;
- the other pixels: mode (ctx 13/14) 2 colours (run coding, ctx 17 + run,
  33 when the pixel across equals the previous) or a palette built as the
  pixels go (hit = previous/across pixel, ctx 17 + run, 32, 33; else a
  fixed-length index or a new colour, from N's colours or 8 raw bits).

The patch is the reference for the details (`zoom_sc_plane`).

The same bitstream is handled in pure Go by `zoom/media/h264sc`, which
converts the share into standard H.264 without decoding it (screen-content
macroblocks become I_PCM); `TestConverterMatchesScreenContentDecoder` in
`zoom/media/ffmpeg` checks it against this patch, frame by frame.
