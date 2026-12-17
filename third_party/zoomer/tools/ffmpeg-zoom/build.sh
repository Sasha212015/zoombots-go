#!/bin/sh
# Builds static libraries for zoomer's screen-share decoder and recorder into
# tools/ffmpeg-zoom/prefix:
#   - OpenH264 (H.264 encoder, BSD)
#   - FFmpeg n9.0.2 with h264-zoom-screen-content.patch (Zoom's screen-content
#     macroblocks, see README.md): libavcodec (H.264 and Opus decoders, AAC and libopenh264
#     encoder), libavformat (MP4), libswscale, libswresample, libavutil, plus an ffmpeg CLI.
# The Go package zoom/media/ffmpeg links against them with cgo.
#
#   tools/ffmpeg-zoom/build.sh [prefix]
#
# Needs git, make, a C/C++ compiler and pkg-config. Sources go to
# tools/ffmpeg-zoom/src (gitignored).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
prefix=${1:-"$here/prefix"}
src="$here/src"
jobs=$(sysctl -n hw.ncpu 2>/dev/null || nproc 2>/dev/null || echo 4)
mkdir -p "$src" "$prefix"

# OpenH264
if [ ! -d "$src/openh264" ]; then
  git clone -q --depth 1 --branch v2.6.0 https://github.com/cisco/openh264.git "$src/openh264"
fi
make -C "$src/openh264" -j"$jobs" PREFIX="$prefix" install-static >"$src/openh264.log" 2>&1 ||
  { tail -20 "$src/openh264.log"; exit 1; }
rm -f "$prefix"/lib/libopenh264*.dylib "$prefix"/lib/libopenh264.so*

# FFmpeg with the Zoom patch
if [ ! -d "$src/ffmpeg" ]; then
  git clone -q --depth 1 --branch n9.0.2 https://github.com/FFmpeg/FFmpeg.git "$src/ffmpeg"
  git -C "$src/ffmpeg" apply "$here/h264-zoom-screen-content.patch"
fi
cd "$src/ffmpeg"
PKG_CONFIG_PATH="$prefix/lib/pkgconfig" ./configure --prefix="$prefix" \
  --enable-static --disable-shared --pkg-config-flags=--static \
  --disable-everything --disable-doc --disable-network --disable-autodetect \
  --disable-ffplay --disable-ffprobe --disable-avdevice \
  --enable-libopenh264 \
  --enable-decoder=h264,opus --enable-parser=h264,opus --enable-demuxer=h264,ogg \
  --enable-encoder=libopenh264,aac,rawvideo,pcm_s16le --enable-muxer=mp4,rawvideo,null,wav \
  --enable-demuxer=rawvideo,mov --enable-protocol=file,pipe \
  --enable-filter=psnr,scale,format,null,crop,aresample --enable-swscale --enable-swresample \
  >"$src/ffmpeg-configure.log" 2>&1 || { tail -20 "$src/ffmpeg-configure.log"; exit 1; }
make -j"$jobs" >"$src/ffmpeg-make.log" 2>&1 || { grep -m5 -i error "$src/ffmpeg-make.log"; exit 1; }
make install >>"$src/ffmpeg-make.log" 2>&1
echo "installed into $prefix (ffmpeg CLI: $prefix/bin/ffmpeg)"
