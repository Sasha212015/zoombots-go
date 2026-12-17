// Runs Zoom's own camera video *encoder* (video.simd.wasm, single-threaded
// build) the way the SDK's video worker does when the camera is on, on a
// moving test pattern, and writes every message it would send on the video
// websocket: the reference for zoomer's video sending.
//
//   node video_encode.mjs <capture.jsonl> <out.jsonl> [seconds=3] [WxH=640x360] [fps=15]
//
// The capture (ZOOMER_CAPTURE) provides the meeting key, our user id and our
// own participant nonce. The worker's sequence (its encode start): _Video_Init
// with our SSRC (user id + 2) and sendvideo, the meeting key packet,
// _Add_Video_Cooker_info for ourselves, _Video_Set_Data_Encryption,
// _Video_Start_Encode(w, h, fps, format 2 = I420), _Video_Websocket_Speed,
// then per frame _Video_Encode_YUV with the I420 planes. Output comes through
// js_info_from_wcl_video_data(?, ptr, len, type, sub, ?, raw): the worker
// sends [type][sub][0][0] + the bytes (raw: the bytes as they are), and
// js_info_from_wcl(?, ptr, len) for other messages.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadZoomAudio as loadZoomWorker } from './zoomwasm.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const [capturePath, outPath, secondsArg = '3', sizeArg = '640x360', fpsArg = '15'] = process.argv.slice(2);
if (!capturePath || !outPath) { console.error('usage: node video_encode.mjs <capture.jsonl> <out.jsonl> [seconds] [WxH] [fps]'); process.exit(2); }
const avDir = process.env.AVDIR || path.join(here, 'sdk', 'av');
const hex = (s) => Uint8Array.from(Buffer.from(s, 'hex'));
const recs = fs.readFileSync(capturePath, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l));
const session = recs.find((r) => r.kind === 'session' && r.user_id);
const meetingKey = recs.find((r) => r.kind === 'meeting_key');
const self = recs.find((r) => r.kind === 'participant' && r.user_id === session.user_id);
if (!session || !meetingKey || !self) throw new Error('capture lacks session, meeting_key or our own participant record');
const ssrc = Number(process.env.SSRC || session.user_id + 2);
const [W, H] = sizeArg.split('x').map(Number);
const fps = Number(fpsArg);

// TRACE=out.json with AVDIR holding a wasminstr.mjs-instrumented video.simd.wasm
// (hook Set_Share_Mode): function-entry counts per phase.
let phase = 'setup'; const tracePhases = {};
const WA = !process.env.TRACE ? WebAssembly : (() => {
  const wrap = (imports) => {
    for (const ns of Object.values(imports || {})) if (ns && typeof ns.Set_Share_Mode === 'function') {
      const orig = ns.Set_Share_Mode;
      ns.Set_Share_Mode = (i) => { if (i > 1) { const m = (tracePhases[phase] ||= new Map()); m.set(i, (m.get(i) || 0) + 1); } else orig(i); };
    }
    return imports;
  };
  const W = Object.create(WebAssembly);
  W.Instance = function (mod, imports) { return new WebAssembly.Instance(mod, wrap(imports)); };
  W.instantiate = (src, imports) => WebAssembly.instantiate(src, wrap(imports));
  return W;
})();
const z = await loadZoomWorker({ avDir, glue: 'video_simd.min.js', wasm: 'video.simd.wasm', verbose: !!process.env.ZOOM_VERBOSE, WebAssembly: WA });
const { M, ctx } = z;
const sent = [];
const bytes = (p, n) => Buffer.from(M.HEAPU8.slice(p >>> 0, (p >>> 0) + n)).toString('hex');
ctx.js_info_from_wcl_video_data = (a, ptr, len, type, sub, o, raw) => sent.push({ t_ms: z.clock.perf, via: 'video_data', type, sub, raw: !!raw, data: bytes(ptr, len) });
ctx.js_info_from_wcl = (a, ptr, len) => sent.push({ t_ms: z.clock.perf, via: 'info', type: a, data: bytes(ptr, len) });
for (const n of ['send_data', 'video_rtp_data', 'video_rtcp_data', 'decode_callback', 'SubScribeUpdateVideo', 'on_keyframe_request', 'on_keyframe_request_ex',
  'responseVideoQosData', 'sender_stats_log', 'receiver_stats_log', 'network_quality_callback', 'MCMMonitor_Video_LOG', 'APP_Troubleshoting_Info',
  'Update_Required_Bandwidth', 'Update_Video_Hd_Info', 'SAVE_IV', 'frame_callback', 'frame_callback_webcodec', 'processed_capture_data_callback', 'change_capture_resolution']) {
  if (typeof ctx[n] !== 'function' || n === 'send_data') ctx[n] = (...a) => { if (n === 'send_data') sent.push({ t_ms: z.clock.perf, via: 'send_data', data: bytes(a[0], a[1]) }); };
}

const init = M.cwrap('_Video_Init', 'number', ['number', 'number', 'string', 'string', 'number', 'number', 'number', 'boolean', 'boolean', 'boolean', 'number', 'boolean', 'boolean', 'boolean', 'boolean']);
const feed = M.cwrap('_Video_Try_Analysis', 'number', ['number', 'array', 'number']);
const addCooker = M.cwrap('_Add_Video_Cooker_info', 'number', ['number', 'number', 'number', 'number']);
const setEncryption = M.cwrap('_Video_Set_Data_Encryption', 'number', ['number', 'number']);
const startEncode = M.cwrap('_Video_Start_Encode', 'number', ['number', 'number', 'number', 'number', 'number']);
const speed = M.cwrap('_Video_Websocket_Speed', 'number', ['number', 'number', 'number']);
const encodeYUV = M.cwrap('_Video_Encode_YUV', 'number', ['number', 'number', 'number', 'number', 'number', 'number', 'number', 'number', 'number', 'number', 'number', 'number', 'number', 'boolean', 'number', 'number', 'boolean', 'number', 'number']);

// encode: (ssid, mtu, meeting number, meeting id, 0, 0, encode threads, hw, sendvideo, false, uplimit, false, mobile, crop flags)
const h = init(ssrc, 1200, String(session.meeting_number), session.conf_id || '', 0, 0, 1, false, true, false, 0, false, false, false, false);
if (!h) throw new Error('_Video_Init (encode) returned 0');
const keyPkt = new Uint8Array(44); keyPkt[0] = 102; keyPkt[4] = 2; keyPkt[8] = 32; keyPkt.set(hex(meetingKey.data).subarray(0, 32), 12);
const rcKey = feed(h, keyPkt, keyPkt.length);
const nonce = hex(self.data);
const rcCooker = z.withBytes(nonce, (p) => addCooker(h, session.user_id, p, nonce.length));
const rcEnc = setEncryption(h, 1);
const rcStart = startEncode(h, W, H, fps, 2);
speed(h, 2e6, 0);
const connType = M.cwrap('_Change_Connect_Type', 'number', ['number', 'number']);
const smooth = M.cwrap('_Smooth_Send_For_Qos', 'number', ['number']);
const qosSend = M.cwrap('_Qos_Sender_Send_Data_In_Main_Thread', 'number', ['number']);
const rcConn = connType(h, Number(process.env.CONN ?? 2));
// The server's messages an encoder waits for, as for screen share (whose
// 0x4C mode / 0x49 subscription these are 52 below): 0x18 mode, 0x15 subscription.
const msg = (type, ...words) => { const b = new Uint8Array(4 + 4 * words.length); b[0] = type; const dv = new DataView(b.buffer); words.forEach((w, i) => dv.setUint32(4 + 4 * i, w, true)); return b; };
const ctlMsgs = (process.env.CTL || '0x18:1:0,0x15:1:1:0').split(',').filter(Boolean).map((t) => t.split(':').map(Number));
for (const [type, ...words] of ctlMsgs) {
  const m = msg(type, ...words);
  const rc = feed(h, m, m.length);
  if (process.env.DEBUG_ENC) console.log('server message', type.toString(16), words, 'rc', rc);
}
if (process.env.DEBUG_ENC) console.log('rc key', rcKey, 'cooker', rcCooker, 'encryption', rcEnc, 'start', rcStart);

phase = 'media';
const ySize = W * H, cSize = ySize / 4;
const buf = M._malloc(ySize * 3 / 2);
const frames = Math.round(Number(secondsArg) * fps);
for (let k = 0; k < frames; k++) {
  const Y = M.HEAPU8.subarray(buf, buf + ySize), U = M.HEAPU8.subarray(buf + ySize, buf + ySize + cSize), V = M.HEAPU8.subarray(buf + ySize + cSize, buf + ySize + 2 * cSize);
  for (let y = 0; y < H; y++) for (let x = 0; x < W; x++) Y[y * W + x] = (x + y + 4 * k) & 255; // moving diagonal bars
  for (let y = 0; y < H / 2; y++) for (let x = 0; x < W / 2; x++) { U[y * (W / 2) + x] = 128 + ((x - k) & 63) - 32; V[y * (W / 2) + x] = 128 + ((y + k) & 63) - 32; }
  const rc = encodeYUV(h, buf, ySize, buf + ySize, cSize, buf + ySize + cSize, cSize, W, W / 2, W / 2, 0, 0, 2, false, 0, k, false, 0, 0);
  if (process.env.DEBUG_ENC && k < 3) console.log('encode', k, 'rc', rc, 'sent so far', sent.length);
  for (let t = 0; t < 1000 / fps; t += 5) { z.advance(5); smooth(h); qosSend(h); }
}
for (let t = 0; t < 500; t += 5) { z.advance(5); smooth(h); qosSend(h); }
fs.writeFileSync(outPath, sent.map((s) => JSON.stringify(s)).join('\n'));
if (process.env.TRACE) fs.writeFileSync(process.env.TRACE, JSON.stringify(Object.fromEntries(Object.entries(tracePhases).map(([k, m]) => [k, [...m].sort((a, b) => b[1] - a[1])]))));
const hist = {}; for (const s of sent) { const k = `${s.via}:${s.type ?? ''}/${s.sub ?? ''}:${s.data.slice(0, 2)}`; hist[k] = (hist[k] || 0) + 1; }
console.log(`ssrc ${ssrc.toString(16)}: ${frames} frames ${W}x${H}@${fps} -> ${sent.length} messages ${JSON.stringify(hist)} -> ${outPath}`);
