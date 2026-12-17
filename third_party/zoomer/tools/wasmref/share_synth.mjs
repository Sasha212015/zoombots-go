// Generates a synthetic screen-share stream with Zoom's own sharing encoder
// (video.simd.wasm driven through sharing_simd.min.js), written as a zoomer
// capture, so screen-share decoding can be tested without a meeting.
//
//   node share_synth.mjs <out.jsonl> [frames=150] [WxH=1280x720]
//
// Output:
//   out.jsonl          capture: session, meeting_key, participant (the sender)
//                      and ws/"s" frames [0x4D, 0, 0, 0][RTP] as the encoder
//                      hands them to its websocket
//   out.jsonl.src.yuv  the I420 frames that were fed to the encoder
//
// The encoder silently drops frames until the server has told it two things
// on the sharing websocket (found by tracing the wasm; the worker passes them
// through _Sharing_Encode_Try_Analysis like any other server message):
//   0x4C  share session [0x4C, 3 bytes][session:u32le][flag:u32le] (the
//         session goes into every packet's extension 7)
//   0x49  subscription [0x49, 3 bytes][subscribed:u32le][subscribers:u32le][flag:u32le]
// Without 0x4C, frames go to a queue only the multi-threaded build drains;
// without a subscriber (second field > 0) nothing is encoded.
// Key, nonce and ids are fixed test values, not from a real meeting.
// SYNTH_NOENC=1 turns encryption off (payloads keep their IV framing), handy
// for looking at the packetization.
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { loadZoomAudio as loadZoomWorker } from './zoomwasm.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const [outPath, framesArg = '150', sizeArg = '1280x720'] = process.argv.slice(2);
if (!outPath) { console.error('usage: node share_synth.mjs <out.jsonl> [frames] [WxH]'); process.exit(2); }
const FRAMES = Number(framesArg); const [W, H] = sizeArg.split('x').map(Number);
const FRAME_MS = 100; // 10 fps, a typical screen-share rate
const avDir = path.join(here, 'sdk', 'av');
if (!fs.existsSync(avDir)) { console.error('missing sdk/av, run ./fetch-sdk.sh first'); process.exit(2); }

export const SYNTH = {
  senderUserId: 16778240, // also the share SSRC
  viewerUserId: 16779264,
  meetingKey: crypto.createHash('sha256').update('zoomer synthetic share meeting key').digest(),
  secretNonce: Buffer.from('zoomer-synth-sn!'),
  encryptType: 2,
};

const z = await loadZoomWorker({ avDir, glue: 'sharing_simd.min.js', wasm: 'video.simd.wasm', verbose: !!process.env.ZOOM_VERBOSE });
const { M, ctx } = z;
const cw = (n, ret, args) => M.cwrap(n, ret, args);
const init = cw('_Sharing_Encode_Init', 'number', ['number', 'number', 'number', 'number', 'number', 'number', 'boolean', 'boolean', 'boolean']);
const setKey = cw('_Set_Sharing_Encryption_Key_Directly', 'number', ['number', 'number', 'number', 'number']);
const addRoster = cw('_Add_Roster_Info_Directly', 'number', ['number', 'number', 'number', 'number']);
const setEncryption = cw('_Sharing_Set_Data_Encryption', 'number', ['number', 'number']);
const serverMsg = cw('_Sharing_Encode_Try_Analysis', 'number', ['number', 'array', 'number']);
const encode = cw('_Sharing_Encode', 'number', ['number', 'number', 'number', 'number', 'number', 'number']);

// UI/network callbacks: no-ops offline.
for (const n of ['APP_Troubleshoting_Info', 'MCMMonitor_Sharing_LOG', 'Send_Out_Qos', 'SubScribeUpdateSharing', 'Update_WebSokcet_Speed',
  'responseSharingQosData', 'on_share_encode_start', 'Update_Required_Bandwidth', 'SAVE_IV', 'share_rtcp_raw_data', 'share_rtcp_data',
  'share_mouse_raw_data', 'share_mouse_data', 'js_info_from_wcl', 'Set_Share_Mode_js', 'reportSenderNTPTime']) ctx[n] = () => {};
const packets = [];
// share_rtp_raw_data(ptr, len, type): the worker sends [type, 0, 0, 0] + data on the sharing websocket.
ctx.share_rtp_raw_data = (ptr, len, type) => {
  const b = Buffer.alloc(4 + len); b[0] = type; b.set(M.HEAPU8.subarray(ptr, ptr + len), 4);
  packets.push({ t: z.clock.perf, b });
};
// share_rtp_data batches the same packets for a different transport; ignore it.
ctx.share_rtp_data = () => {};

// Encoder init as the worker's Cc(): (ssid, 0, 0, savedIv, savedIvLen, uplimit, false, encode=true, false).
const h = init(SYNTH.senderUserId, 0, 0, 0, 0, 0, false, true, false);
if (!h) throw new Error('_Sharing_Encode_Init returned 0');
z.withBytes(SYNTH.meetingKey, (p) => setKey(h, p, SYNTH.meetingKey.length, SYNTH.encryptType));
z.withBytes(SYNTH.secretNonce, (p) => addRoster(h, SYNTH.senderUserId, p, SYNTH.secretNonce.length));
setEncryption(h, process.env.SYNTH_NOENC ? 0 : 1);
const msg = (type, ...words) => { const b = new Uint8Array(4 + 4 * words.length); b[0] = type; const dv = new DataView(b.buffer); words.forEach((w, i) => dv.setUint32(4 + 4 * i, w, true)); return b; };
for (const m of [msg(0x4c, 1, 0), msg(0x49, 1, 1, 0)]) if (serverMsg(h, m, m.length) !== 0) throw new Error(`server message 0x${m[0].toString(16)} rejected`);

const size = W * H * 3 / 2; const buf = M._malloc(size);
const src = fs.openSync(outPath + '.src.yuv', 'w');
for (let f = 0; f < FRAMES; f++) {
  const frame = M.HEAPU8.subarray(buf, buf + size);
  drawScreen(frame, f);
  fs.writeSync(src, frame);
  encode(h, buf, size, W, H, 2 /* I420 */);
  for (let t = 0; t < FRAME_MS; t += 10) z.advance(10);
}
for (let i = 0; i < 100; i++) z.advance(10);
fs.closeSync(src);

const lines = [
  { t_ms: 0, kind: 'session', user_id: SYNTH.viewerUserId, zoom_id: '', meeting_number: '0', conf_id: 'synthetic' },
  { t_ms: 0, kind: 'meeting_key', data: SYNTH.meetingKey.toString('hex') },
  { t_ms: 0, kind: 'participant', user_id: SYNTH.senderUserId, data: SYNTH.secretNonce.toString('hex') },
  ...packets.map((p) => ({ t_ms: p.t, kind: 'ws', stream: 's', data: p.b.toString('hex') })),
];
fs.writeFileSync(outPath, lines.map((l) => JSON.stringify(l)).join('\n') + '\n');
const bytes = packets.reduce((a, p) => a + p.b.length, 0);
console.log(`encoded ${FRAMES} frames ${W}x${H} -> ${packets.length} packets, ${bytes} bytes -> ${outPath}`);

// A desktop-like picture that changes the way screens do: a static background
// and window chrome, a text area that scrolls, a blinking caret, a moving
// pointer-sized block, and every 50 frames a window switch (big change).
function drawScreen(p, f) {
  const Y = p.subarray(0, W * H), U = p.subarray(W * H, W * H * 5 / 4), V = p.subarray(W * H * 5 / 4);
  const scene = Math.floor(f / 50) % 3;
  for (let y = 0; y < H; y++) for (let x = 0; x < W; x++) Y[y * W + x] = 40 + ((x >> 6) + (y >> 6)) % 2 * 6;
  U.fill([128, 150, 110][scene]); V.fill([128, 110, 150][scene]);
  const rect = (x0, y0, w, h, v, u, vv) => {
    for (let y = Math.max(0, y0); y < Math.min(H, y0 + h); y++) Y.fill(v, y * W + Math.max(0, x0), y * W + Math.min(W, x0 + w));
    if (u === undefined) return;
    for (let y = Math.max(0, y0 >> 1); y < Math.min(H >> 1, (y0 + h) >> 1); y++) { U.fill(u, y * (W >> 1) + Math.max(0, x0 >> 1), y * (W >> 1) + Math.min(W >> 1, (x0 + w) >> 1)); V.fill(vv, y * (W >> 1) + Math.max(0, x0 >> 1), y * (W >> 1) + Math.min(W >> 1, (x0 + w) >> 1)); }
  };
  const wx = W >> 3, wy = H >> 3, ww = W * 3 >> 2, wh = H * 3 >> 2;
  rect(wx, wy, ww, wh, 235, 128, 128); // window
  rect(wx, wy, ww, 28, 90, 160, 100); // title bar
  const lineH = 18, scroll = (f * 3) % lineH, first = Math.floor(f * 3 / lineH);
  for (let row = 0; row * lineH < wh - 40; row++) { // text lines: pseudo-random "words"
    const y = wy + 36 + row * lineH - scroll; if (y < wy + 30) continue;
    let x = wx + 12; let r = (first + row) * 2654435761 >>> 0;
    while (x < wx + ww - 60) { r = (r * 1103515245 + 12345) >>> 0; const len = 12 + (r >>> 26) * 4; if (x + len > wx + ww - 20) break; rect(x, y, len, 10, 30 + scene * 20); x += len + 8; }
  }
  if ((f >> 2) & 1) rect(wx + 40, wy + wh - 30, 2, 14, 0); // caret
  const px = (f * 17) % (W - 16), py = (f * 9) % (H - 16); rect(px, py, 12, 18, 255); // pointer
}
