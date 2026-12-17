#!/bin/sh
# Downloads Zoom's public Meeting SDK npm tarball and extracts lib/av
# (audio worker glue + wasm) into ./sdk. Usage: ./fetch-sdk.sh [version]
set -eu
cd "$(dirname "$0")"
VERSION="${1:-6.10.0}"
rm -rf sdk && mkdir -p sdk/tmp
(cd sdk/tmp && npm pack "@zoom/meetingsdk@${VERSION}" --silent >/dev/null)
tar xzf sdk/tmp/zoom-meetingsdk-"${VERSION}".tgz -C sdk/tmp
mv sdk/tmp/package/dist/lib/av sdk/av
echo "${VERSION}" > sdk/VERSION
rm -rf sdk/tmp
ls sdk/av/audio*.wasm sdk/av/audio_simd.min.js
