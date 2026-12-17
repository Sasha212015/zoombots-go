// Replays the video part of a zoomer session capture through Zoom's own video
// WASM engine and writes the frames it decodes, as a reference for our H.264.
//
//   node video_replay.mjs <capture.jsonl> [outDir] [ours.h264]
//
// Output:
//   out/zoom_video.yuv          Zoom-decoded frames, I420, cropped, concatenated
//   out/zoom_video_frames.jsonl one line per frame: ssrc, size, ntp time, md5
//   out/zoom_video_sent.jsonl   what the engine sent on the video socket (keyframe requests)
// With ours.h264 and ffmpeg on PATH, also decodes our stream and reports how
// many of Zoom's frames appear bit-exactly in ours. H.264 decoding is
// bit-exact by spec, so a correct bitstream reproduces Zoom's pixels exactly.
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { loadZoomAudio as loadZoomWorker } from './zoomwasm.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const [capturePath, outDir = path.join(here, 'out'), oursH264] = process.argv.slice(2);
if (!capturePath) { console.error('usage: node video_replay.mjs <capture.jsonl> [outDir] [ours.h264]'); process.exit(2); }
const avDir = path.join(here, 'sdk', 'av');
if (!fs.existsSync(avDir)) { console.error('missing sdk/av, run ./fetch-sdk.sh first'); process.exit(2); }
fs.mkdirSync(outDir, { recursive: true });

const hex = (s) => Uint8Array.from(Buffer.from(s, 'hex'));
const recs = fs.readFileSync(capturePath, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l));
const session = recs.find((r) => r.kind === 'session' && r.user_id);
const meetingKey = recs.find((r) => r.kind === 'meeting_key');
const participants = new Map(recs.filter((r) => r.kind === 'participant').map((r) => [r.user_id, hex(r.data)]));
const frames = recs.filter((r) => r.kind === 'ws' && r.stream === 'v').map((r) => ({ t: r.t_ms, data: hex(r.data) }));
if (!session || !meetingKey) throw new Error('capture lacks session or meeting_key record');
console.log(`capture: ${frames.length} video ws frames (${frames.filter((f) => f.data[0] === 0x67).length} media), ${participants.size} participants`);

const z = await loadZoomWorker({ avDir, glue: 'video_simd.min.js', wasm: 'video.simd.wasm', verbose: !!process.env.ZOOM_VERBOSE });
const { M, ctx } = z;
const init = M.cwrap('_Video_Init', 'number', ['number', 'number', 'string', 'string', 'number', 'number', 'number', 'boolean', 'boolean', 'boolean', 'number', 'boolean', 'boolean', 'boolean', 'boolean', 'boolean']);
const feed = M.cwrap('_Video_Try_Analysis', 'number', ['number', 'array', 'number']);
const addCooker = M.cwrap('_Add_Video_Cooker_info', 'number', ['number', 'number', 'number', 'number']);
const setEncryption = M.cwrap('_Video_Set_Data_Encryption', 'number', ['number', 'number']);

// Decode-side init as the worker does it: (userid, mtu, meetingnumb, meetingid,
// 0, 0, decodeThreads=1, hw=false, sendvideo=false, false, uplimit=0, false x5).
// The single-threaded build always software-decodes, so hw is irrelevant here.
const h = init(session.user_id, 1200, String(session.meeting_number), session.conf_id || '', 0, 0, 1, false, false, false, 0, false, false, false, false, false);
if (!h) throw new Error('_Video_Init returned 0');
setEncryption(h, 1);
const keyPkt = new Uint8Array(44); keyPkt[0] = 102; keyPkt[4] = 2; keyPkt[8] = 32; keyPkt.set(hex(meetingKey.data).subarray(0, 32), 12);
feed(h, keyPkt, keyPkt.length);
for (const [uid, sn] of participants) z.withBytes(sn, (p) => addCooker(h, uid, p, sn.length));

// Callbacks that would talk to the network or the UI; offline they are no-ops.
for (const n of ['js_info_from_wcl', 'js_info_from_wcl_video_data', 'send_data', 'video_rtp_data', 'video_rtcp_data',
  'decode_callback', 'SubScribeUpdateVideo', 'on_keyframe_request', 'on_keyframe_request_ex', 'responseVideoQosData',
  'sender_stats_log', 'receiver_stats_log', 'network_quality_callback', 'MCMMonitor_Video_LOG', 'APP_Troubleshoting_Info',
  'Update_Required_Bandwidth', 'Update_Video_Hd_Info', 'SAVE_IV', 'frame_callback_webcodec']) ctx[n] = () => {};
// Keyframe requests mark where Zoom's decoder lost the reference chain. Live,
// the sender answers with a keyframe; offline nobody does, so decoding pauses
// until the next periodic keyframe.
const keyframeRequests = [];
ctx.on_keyframe_request = ctx.on_keyframe_request_ex = (ssrc) => keyframeRequests.push({ t_ms: z.clock.perf, ssrc: ssrc >>> 0 });
// What the engine writes to the video socket (js_info_from_wcl(type, ptr, len)),
// e.g. its 0x11 keyframe requests: zoom_video_sent.jsonl.
const sent = [];
ctx.js_info_from_wcl = (a, b, c) => {
  const buf = M.HEAPU8;
  const pick = (ptr, len) => (ptr >>> 0) > 0 && len > 0 && len < 65536 && (ptr >>> 0) + len <= buf.length ? Buffer.from(buf.subarray(ptr >>> 0, (ptr >>> 0) + len)).toString('hex') : null;
  sent.push({ t_ms: z.clock.perf, type: a, data: pick(b, c) ?? pick(a, b) });
};

const yuvOut = fs.openSync(path.join(outDir, 'zoom_video.yuv'), 'w');
const index = [];
// frame_callback(ptr, len, ntpPtr, ssrc, width, height, cropX, cropY, cropW, cropH, rotation, ...)
ctx.frame_callback = (ptr, len, ntpPtr, ssrc, w, hgt, cx, cy, cw, ch, rotation) => {
  const ntp = new DataView(M.HEAPU8.buffer, ntpPtr, 8).getBigUint64(0, true);
  const yuv = M.HEAPU8.subarray(ptr, ptr + len);
  const cropped = cropI420(yuv, w, hgt, cx, cy, cw, ch);
  fs.writeSync(yuvOut, cropped);
  index.push({ i: index.length, ssrc: ssrc >>> 0, width: cw, height: ch, ntp: ntp.toString(), t_ms: z.clock.perf, md5: crypto.createHash('md5').update(cropped).digest('hex') });
};

// The SDK worker receives video RTP as type-0x02 packets: [0x02, 3 bytes][RTP].
// Our websocket carries 0x67 frames with RTP at offset 28 (see zoom/streams.go),
// so rewrap them; Zoom's engine ignores bytes 1-3.
const t0 = frames.length ? frames[0].t : 0; let vt = 0; const rcs = {};
for (const f of frames) {
  while (vt < f.t - t0) { z.advance(10); vt += 10; }
  if (f.data[0] === 0x00 || f.data[0] === 102) continue;
  let pkt = f.data;
  if (f.data[0] === 0x67) { const rtp = f.data.subarray(28); pkt = new Uint8Array(4 + rtp.length); pkt[0] = 2; pkt.set(rtp, 4); }
  const rc = feed(h, pkt, pkt.length); rcs[rc] = (rcs[rc] || 0) + 1;
}
for (let i = 0; i < 300; i++) z.advance(10);
fs.closeSync(yuvOut);
fs.writeFileSync(path.join(outDir, 'zoom_video_frames.jsonl'), index.map((x) => JSON.stringify(x)).join('\n'));
fs.writeFileSync(path.join(outDir, 'zoom_video_sent.jsonl'), sent.map((x) => JSON.stringify(x)).join('\n'));
const sizes = [...new Set(index.map((x) => `${x.width}x${x.height}`))];
console.log(`Zoom decode: feed rcs=${JSON.stringify(rcs)} frames=${index.length} sizes=${sizes} -> ${path.join(outDir, 'zoom_video.yuv')}`);
const stalls = index.slice(1).map((f, i) => [index[i].t_ms, f.t_ms]).filter(([a, b]) => b - a > 1000);
for (const [a, b] of stalls) console.log(`  no frames from ${(a / 1000).toFixed(1)}s to ${(b / 1000).toFixed(1)}s`);
if (keyframeRequests.length) console.log(`  keyframe requests: ${keyframeRequests.length}, first at ${keyframeRequests.slice(0, 5).map((k) => (k.t_ms / 1000).toFixed(1) + 's').join(', ')}`);

if (oursH264) { checkDecodable(oursH264); compareWithOurs(oursH264); }

function cropI420(buf, w, hgt, cx, cy, cw, ch) {
  if (!cw || !ch || (cw === w && ch === hgt && !cx && !cy)) return Buffer.from(buf.subarray(0, w * hgt * 3 / 2));
  const out = Buffer.alloc(cw * ch * 3 / 2); let o = 0;
  for (let y = 0; y < ch; y++) { out.set(buf.subarray((cy + y) * w + cx, (cy + y) * w + cx + cw), o); o += cw; }
  const uOff = w * hgt, vOff = uOff + (w / 2) * (hgt / 2);
  for (const base of [uOff, vOff]) for (let y = 0; y < ch / 2; y++) {
    const row = base + (cy / 2 + y) * (w / 2) + cx / 2; out.set(buf.subarray(row, row + cw / 2), o); o += cw / 2;
  }
  return out;
}

function compareWithOurs(h264) {
  let ffmpeg = process.env.FFMPEG || 'ffmpeg';
  try { execFileSync(ffmpeg, ['-version'], { stdio: 'ignore' }); } catch {
    console.log('compare skipped: ffmpeg not found (install it or set FFMPEG=/path/to/ffmpeg)'); return;
  }
  if (!index.length) { console.log('compare skipped: Zoom decoded no frames'); return; }
  // framemd5 hashes each decoded frame as packed yuv420p, the same bytes we
  // hash above. -noautoscale keeps native sizes across resolution switches
  // (otherwise ffmpeg rescales to the first size and nothing matches).
  const out = execFileSync(ffmpeg, ['-hide_banner', '-loglevel', 'error', '-i', h264, '-noautoscale', '-pix_fmt', 'yuv420p', '-f', 'framemd5', '-'], { maxBuffer: 1 << 28 }).toString();
  const ours = new Set(out.split('\n').filter((l) => l && !l.startsWith('#')).map((l) => l.split(',').pop().trim()));
  const matched = index.filter((x) => ours.has(x.md5)).length;
  console.log(`compare: ours decoded ${ours.size} distinct frames; ${matched}/${index.length} of Zoom's frames appear bit-exactly in ours`);
}

// Structural check of our H.264, needing no decoder: a picture is decodable if
// no reference picture is missing between it and the last IDR. Missing
// references show up as frame_num jumps (the SPS forbids gaps). Zoom's decoder
// skips exactly the undecodable pictures (offline nobody answers its keyframe
// requests), so the decodable count should equal the frames Zoom decoded.
function checkDecodable(h264) {
  const d = fs.readFileSync(h264);
  const spsById = new Map(), ppsToSps = new Map();
  let pictures = 0, decodable = 0, idrs = 0, gaps = 0, broken = false, prev = null;
  for (const nal of splitNals(d)) {
    const type = nal[0] & 0x1f, refIdc = (nal[0] >> 5) & 3, br = bitReader(unescape(nal.subarray(1)));
    if (type === 7) { const sps = parseSps(br); spsById.set(sps.id, sps); continue; }
    if (type === 8) { const pps = br.ue(); ppsToSps.set(pps, br.ue()); continue; }
    if (type !== 1 && type !== 5) continue;
    if (br.ue() !== 0) continue; // first_mb_in_slice != 0: not a new picture
    br.ue(); const sps = spsById.get(ppsToSps.get(br.ue()));
    if (!sps) { broken = true; pictures++; continue; }
    const frameNum = br.u(sps.log2MaxFrameNum);
    pictures++;
    if (type === 5) { idrs++; broken = false; }
    else if (prev && prev.sps === sps) {
      const expect = prev.ref ? (prev.frameNum + 1) % (1 << sps.log2MaxFrameNum) : prev.frameNum;
      if (frameNum !== expect && frameNum !== prev.frameNum) { gaps++; if (!sps.gapsAllowed) broken = true; }
    }
    if (!broken) decodable++;
    prev = { sps, frameNum, ref: refIdc !== 0 };
  }
  console.log(`structure: ours has ${pictures} pictures, ${idrs} IDR, ${gaps} missing reference frames -> ${decodable} decodable; Zoom decoded ${index.length}` +
    (decodable === index.length ? ' (match)' : ' (MISMATCH)'));
}

function splitNals(d) {
  const out = []; let start = -1;
  for (let i = 0; i + 2 < d.length; i++) {
    if (d[i] === 0 && d[i + 1] === 0 && d[i + 2] === 1) { if (start >= 0) out.push(trimZeros(d.subarray(start, i))); start = i + 3; i += 2; }
  }
  if (start >= 0) out.push(trimZeros(d.subarray(start)));
  return out.filter((n) => n.length);
}
function trimZeros(n) { let e = n.length; while (e > 0 && n[e - 1] === 0) e--; return n.subarray(0, e); }
function unescape(b) { // remove emulation prevention bytes
  const out = []; let zeros = 0;
  for (const x of b) { if (zeros >= 2 && x === 3) { zeros = 0; continue; } out.push(x); zeros = x === 0 ? zeros + 1 : 0; }
  return Uint8Array.from(out);
}
function bitReader(b) {
  let p = 0;
  const u = (n) => { let v = 0; for (let i = 0; i < n; i++) { v = v * 2 + ((b[p >> 3] >> (7 - (p & 7))) & 1); p++; } return v; };
  const ue = () => { let z = 0; while (u(1) === 0 && z < 32) z++; return 2 ** z - 1 + u(z); };
  const se = () => { const v = ue(); return v & 1 ? (v + 1) / 2 : -v / 2; };
  return { u, ue, se };
}
function parseSps(br) {
  const profile = br.u(8); br.u(8); br.u(8); const id = br.ue();
  if ([100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135].includes(profile)) {
    const chroma = br.ue(); if (chroma === 3) br.u(1);
    br.ue(); br.ue(); br.u(1);
    if (br.u(1)) for (let i = 0; i < (chroma !== 3 ? 8 : 12); i++) if (br.u(1)) { let last = 8, next = 8; for (let j = 0; j < (i < 6 ? 16 : 64); j++) { if (next) next = (last + br.se() + 256) % 256; last = next || last; } }
  }
  const log2MaxFrameNum = br.ue() + 4, pocType = br.ue();
  if (pocType === 0) br.ue(); else if (pocType === 1) { br.u(1); br.se(); br.se(); const n = br.ue(); for (let i = 0; i < n; i++) br.se(); }
  br.ue(); const gapsAllowed = br.u(1) === 1;
  return { id, log2MaxFrameNum, gapsAllowed };
}
