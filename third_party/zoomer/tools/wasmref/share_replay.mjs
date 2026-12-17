// Replays a zoomer screen-share capture through Zoom's own share decoder
// (the multi-threaded build: video_share_mtsimd.min.js + video.mtsimd.wasm,
// pthreads on Node worker_threads) and writes every frame it decodes.
//
//   node share_replay.mjs <capture.jsonl> <outDir> [speed=1]
//
// Output:
//   outDir/zoom_share.yuv           I420 frames as Zoom's decoder renders them (cropped to the valid region)
//   outDir/zoom_share_frames.jsonl  per frame: ssrc, size, region, ts, md5
//   outDir/zoom_share_sent.jsonl    what the decoder sent on the sharing websocket (keyframe requests)
//
// The decoder runs on its own real-time threads, so the capture is replayed in
// real time (speed > 1 compresses it, at the risk of the jitter buffer dropping).
//
// Getting Zoom's decoder to run offline took three things (SDK 6.10.0):
// - receive channels need the stream index the packets carry in RTP header
//   extension 7; packets with another index are silently dropped,
// - the decoder thread calls sharing_decode_channel_change() synchronously on
//   the main thread; the glue's version needs SDK UI state and throws, which
//   leaves the thread blocked, so it is stubbed here,
// - zoommt.mjs drains the main thread's mailbox itself.
//
// Debugging: TRACE=out.json with AVDIR=<dir with a wasminstr.mjs-instrumented
// video.mtsimd.wasm> records per-thread function-entry counts and the last
// functions each thread entered; LOGLEVEL=5 THREAD_LOG=1 shows the decode
// controller's own log; STOP_AFTER_MEDIA=n stops after n RTP packets.
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { loadZoomMT } from './zoommt.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const [capturePath, outDir, speedArg = '1'] = process.argv.slice(2);
if (!capturePath || !outDir) { console.error('usage: node share_replay.mjs <capture.jsonl> <outDir> [speed]'); process.exit(2); }
const speed = Number(speedArg);
const avDir = process.env.AVDIR || path.join(here, 'sdk', 'av');
// TRACE=out.json with AVDIR holding a wasminstr.mjs-instrumented video.mtsimd.wasm:
// per-thread function-entry counts before and after the media is fed.
const TRACE = process.env.TRACE;
fs.mkdirSync(outDir, { recursive: true });
const hex = (s) => Uint8Array.from(Buffer.from(s, 'hex'));
const recs = fs.readFileSync(capturePath, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l));
const session = recs.find((r) => r.kind === 'session');
const meetingKey = recs.find((r) => r.kind === 'meeting_key');
const participants = recs.filter((r) => r.kind === 'participant');
const frames = recs.filter((r) => r.kind === 'ws' && r.stream === 's');
if (!session || !meetingKey) throw new Error('capture lacks session or meeting_key');

const yuv = fs.openSync(path.join(outDir, 'zoom_share.yuv'), 'w');
const index = []; const sent = []; const cmds = {};
const t0 = performance.now();
function onThreadMessage(msg) {
  if (msg.cmd === 'wcl_trace_log' || msg.cmd === 'addMonitorLog') { if (process.env.LOGLEVEL) console.log('zoom log:', msg.log ?? Buffer.from(msg.data || []).toString()); return; }
  cmds[msg.cmd === '__hook' ? 'hook:' + msg.name : msg.cmd] = (cmds[msg.cmd === '__hook' ? 'hook:' + msg.name : msg.cmd] || 0) + 1;
  if (msg.cmd === '__hook') { sent.push({ t_ms: performance.now() - t0, name: msg.name, args: msg.args }); return; }
  // Bytes the decoder wants sent on the sharing websocket (keyframe requests go this way).
  if (msg.cmd === 'Send_Data') { sent.push({ t_ms: performance.now() - t0, cmd: msg.cmd, data: Buffer.from(msg.__bytes || []).toString('hex') }); return; }
  if (msg.cmd === 'sharing_decode_render') {
    const { format_width: w, format_height: h, rgnvalid_x: x, rgnvalid_y: y, rgnvalid_width: cw, rgnvalid_height: ch } = msg;
    const frame = crop(msg.__bytes, w, h, x, y, cw, ch);
    fs.writeSync(yuv, frame);
    index.push({ i: index.length, t_ms: performance.now() - t0, ssrc: msg.ssrc >>> 0, ts: msg.ts, w, h, x, y, cw, ch, len: msg.data_len, md5: crypto.createHash('md5').update(frame).digest('hex') });
  }
}
const z = await loadZoomMT({ avDir, verbose: !!process.env.ZOOM_VERBOSE, threadHooks: [], onThreadMessage, trace: TRACE ? { funcs: 20000, rows: 16 } : null });
const snap = () => TRACE ? Array.from({ length: 16 }, (_, r) => Array.from(z.traceCounts(r))) : null;
const { M, ctx, run } = z;
// Main-thread callbacks the decode threads run synchronously through the
// mailbox (EM_ASM ..._sync_on_main_thread). The glue's versions need the SDK's
// UI state and throw here, which leaves the calling thread blocked forever.
const channelChanges = [];
ctx.sharing_decode_channel_change = (...a) => channelChanges.push(a);
const cw = (n, r, a) => M.cwrap(n, r, a);
const createThread = cw('_create_sharing_decode_thread', 'number', []);
const init = cw('_signal_sharing_controller_decode_init_info', 'number', ['number', 'string', 'string', 'number', 'number', 'number', 'boolean']);
const setKey = cw('_signal_sharing_controller_decode_meeting_key', 'number', ['number', 'number', 'number', 'boolean']);
const roster = cw('_signal_sharing_controller_decode_roster_info', 'number', ['number', 'number', 'number', 'boolean', 'number']);
const cooker = cw('_signal_sharing_controller_decode_meeting_cooker', 'number', ['number', 'number', 'number', 'number']);
const revChannel = cw('_signal_sharing_controller_decode_rev_channel', 'number', ['number', 'number', 'number', 'number', 'boolean']);
const pdu = cw('_signal_sharing_controller_decode_pdu_info', 'number', ['number', 'number', 'boolean']);
// Controller log level (f512 logs when HEAP32[1383324/4] >= 4; video.mtsimd.wasm of SDK 6.10.0).
if (process.env.LOGLEVEL) M.HEAP32[1383324 >> 2] = Number(process.env.LOGLEVEL);
const MAIN = !process.env.MAIN_SESSION ? false : true; // the glue creates the share decoder with mainSession=false

// Load one pthread worker and let the decode controller thread start on it, as the glue does.
// (Stock Emscripten loadWasmModuleToWorker returns a promise; the glue's
// callback form only exists once its own init has replaced it.)
run('PThread.allocateUnusedWorker()');
const w = run('PThread.unusedWorkers[PThread.unusedWorkers.length-1]');
await run('PThread').loadWasmModuleToWorker(w);
console.log('create thread rc', createThread());
await sleep(500);

const malloced = (bytes) => { const p = M._malloc(bytes.length || 1); M.HEAPU8.set(bytes, p); return p; };
console.log('init rc', init(session.user_id, String(session.meeting_number), session.conf_id || '', 0, 0, 0, MAIN));
const key = hex(meetingKey.data);
console.log('key rc', setKey(malloced(key), key.length, 2, MAIN));
for (const p of participants) { const sn = hex(p.data); roster(p.user_id, malloced(sn), sn.length, MAIN, 1); cooker(p.user_id, malloced(sn), sn.length, 1); }
// A receive channel for every share SSRC in the capture, with the stream index
// its packets carry in RTP header extension 7 (STREAM_INDEX overrides).
const channels = new Map();
for (const f of frames) {
  const b = hex(f.data);
  if (b[0] !== 0x4d || b.length < 20) continue;
  const rtp = b.subarray(4); const ssrc = new DataView(rtp.buffer, rtp.byteOffset + 8, 4).getUint32(0);
  if (!channels.has(ssrc) || channels.get(ssrc) === undefined) channels.set(ssrc, rtpExtension(rtp, 7)?.[0]);
}
for (const [ssrc, ext7] of channels) {
  const idx = process.env.STREAM_INDEX !== undefined ? Number(process.env.STREAM_INDEX) : (ext7 ?? 0);
  console.log('receive channel', ssrc, 'stream index', idx, 'rc', revChannel(ssrc, idx, 0, 1, MAIN));
}
await sleep(300);

const before = snap();
// Feed the sharing websocket messages as the glue does (all but type 0 and 37), in real time.
let stopAfter = Number(process.env.STOP_AFTER_MEDIA || 0);
const tStart = performance.now(); const tCap0 = frames.length ? frames[0].t_ms : 0; let fed = 0;
for (const f of frames) {
  const b = hex(f.data);
  if (b[0] === 0 || b[0] === 37) continue;
  const due = (f.t_ms - tCap0) / speed - (performance.now() - tStart);
  if (due > 2) await sleep(due);
  pdu(malloced(b), b.length, MAIN); fed++;
  // STOP_AFTER_MEDIA=n: stop after the n-th 0x4D (RTP) message, to trace a single packet.
  if (process.env.STOP_AFTER_MEDIA && b[0] === 0x4d && --stopAfter <= 0) break;
}
await sleep(3000);
if (TRACE) {
  const after = snap(); const out = {};
  after.forEach((row, r) => { const setup = [], media = []; row.forEach((c, f) => { if (before[r][f]) setup.push([f, before[r][f]]); if (c - before[r][f]) media.push([f, c - before[r][f]]); }); if (setup.length || media.length) out[`t${r}`] = { setup, media }; });
  fs.writeFileSync(TRACE, JSON.stringify(out));
  for (let r = 1; r < 16; r++) { const ring = z.traceRing(r); if (ring?.length && process.env.RING_RAW) fs.writeFileSync(TRACE + `.ring${r}.json`, JSON.stringify(ring)); if (ring?.length) { const d = ring.filter((f, i) => i === 0 || f !== ring[i - 1] && !(f === ring[i - 2] && ring[i - 1] === ring[i - 3])); console.log(`trace t${r} last:`, d.slice(-80).join(' ')); } }
  for (const [k, v] of Object.entries(out)) console.log('trace', k, 'setup funcs', v.setup.length, 'media funcs', v.media.length, 'media calls', v.media.reduce((a, [, c]) => a + c, 0));
}
fs.closeSync(yuv);
fs.writeFileSync(path.join(outDir, 'zoom_share_frames.jsonl'), index.map((x) => JSON.stringify(x)).join('\n') + '\n');
fs.writeFileSync(path.join(outDir, 'zoom_share_sent.jsonl'), sent.map((x) => JSON.stringify(x)).join('\n') + '\n');
const sizes = [...new Set(index.map((x) => `${x.cw}x${x.ch}`))];
console.log(`fed ${fed} messages; Zoom decoded ${index.length} frames ${sizes.join(',')} -> ${path.join(outDir, 'zoom_share.yuv')}`);
console.log('thread messages', JSON.stringify(cmds), 'channel changes', JSON.stringify(channelChanges.slice(0, 4)));
z.close(); process.exit(0);

function sleep(ms) { return new Promise((r) => setTimeout(r, ms)); }
// Data of one-byte RTP header extension `id` (RFC 8285), or undefined.
function rtpExtension(rtp, id) {
  if (!(rtp[0] & 0x10)) return undefined;
  let o = 12 + 4 * (rtp[0] & 15); const len = ((rtp[o + 2] << 8) | rtp[o + 3]) * 4; o += 4; const end = o + len;
  while (o < end && o < rtp.length) {
    if (rtp[o] === 0) { o++; continue; }
    const eid = rtp[o] >> 4, l = (rtp[o] & 15) + 1;
    if (eid === id) return rtp.subarray(o + 1, o + 1 + l);
    o += 1 + l;
  }
  return undefined;
}
function crop(buf, w, h, x, y, cw, ch) {
  if (!cw || !ch || (cw === w && ch === h)) return Buffer.from(buf.subarray(0, w * h * 3 / 2));
  const out = Buffer.alloc(cw * ch * 3 / 2); let o = 0;
  for (let r = 0; r < ch; r++) { out.set(buf.subarray((y + r) * w + x, (y + r) * w + x + cw), o); o += cw; }
  const uOff = w * h, vOff = uOff + (w / 2) * (h / 2);
  for (const base of [uOff, vOff]) for (let r = 0; r < ch / 2; r++) { const row = base + (y / 2 + r) * (w / 2) + x / 2; out.set(buf.subarray(row, row + cw / 2), o); o += cw / 2; }
  return out;
}
