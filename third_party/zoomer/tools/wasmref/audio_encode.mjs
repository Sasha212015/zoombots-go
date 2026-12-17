// Runs Zoom's own audio *encoder* (audio.simd.wasm, single-threaded build) the
// way the SDK's audio worker does when the microphone is on, on a synthetic
// tone, and writes every packet it would send on the audio websocket: the
// reference for zoomer's audio sending.
//
//   node audio_encode.mjs <capture.jsonl> <out.jsonl> [seconds=2]
//
// The capture (ZOOMER_CAPTURE) provides the meeting key, our user id and
// our own participant nonce (Zoom encrypts with the sender's). The worker's
// sequence, from its "startAudioEncode" handler: _Audio_Init in encode mode
// with our SSRC, the meeting key packet, _Add_Cooker_info for ourselves,
// _MuteUnmuteState(UNMUTE), _Change_Connect_Type, then every 10 ms
// _Deliver_Recorded_Data (480 float samples) and _Smooth_Send_For_Qos;
// packets come out through audio_encode_frame_callback(ptr, len, media,
// handle), which the worker writes to the websocket as is.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadZoomAudio } from './zoomwasm.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const [capturePath, outPath, secondsArg = '2'] = process.argv.slice(2);
if (!capturePath || !outPath) { console.error('usage: node audio_encode.mjs <capture.jsonl> <out.jsonl> [seconds]'); process.exit(2); }
const avDir = process.env.AVDIR || path.join(here, 'sdk', 'av');
const hex = (s) => Uint8Array.from(Buffer.from(s, 'hex'));
const recs = fs.readFileSync(capturePath, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l));
const session = recs.find((r) => r.kind === 'session' && r.user_id);
const meetingKey = recs.find((r) => r.kind === 'meeting_key');
const self = recs.find((r) => r.kind === 'participant' && r.user_id === session.user_id);
if (!session || !meetingKey || !self) throw new Error('capture lacks session, meeting_key or our own participant record');
const ssrc = Number(process.env.SSRC || session.user_id + 1);

// TRACE=out.json with AVDIR holding a wasminstr.mjs-instrumented audio.simd.wasm
// (hook __resumeException): function-entry counts per phase.
const traceCounts = new Map(); let phase = 'setup'; const tracePhases = {};
const WA = !process.env.TRACE ? WebAssembly : (() => {
  const wrap = (imports) => {
    for (const ns of Object.values(imports || {})) if (ns && typeof ns.__resumeException === 'function') {
      const orig = ns.__resumeException;
      ns.__resumeException = (i) => { if (i >= 0 && i < 100000) { const m = (tracePhases[phase] ||= new Map()); m.set(i, (m.get(i) || 0) + 1); } else orig(i); };
    }
    return imports;
  };
  const W = Object.create(WebAssembly);
  W.Instance = function (mod, imports) { return new WebAssembly.Instance(mod, wrap(imports)); };
  W.instantiate = (src, imports) => WebAssembly.instantiate(src, wrap(imports));
  W.instantiateStreaming = (src, imports) => WebAssembly.instantiateStreaming(src, wrap(imports));
  return W;
})();
const z = await loadZoomAudio({ avDir, verbose: !!process.env.ZOOM_VERBOSE, WebAssembly: WA });
const { M, api, withBytes } = z;
const sent = [];
z.ctx.send_data = (ptr, len) => sent.push({ t_ms: z.clock.perf, data: Buffer.from(M.HEAPU8.slice(ptr, ptr + len)).toString('hex') });
z.ctx.SAVE_IV = () => {};
// every JS callback the engine may send through
for (const n of ['send_data_to_rwg', 'pump_rtp_data', 'mesh_recv_audio_data']) {
  const orig = z.ctx[n];
  z.ctx[n] = (...a) => { if (process.env.DEBUG_ENC) console.log('[cb]', n, a.map((x) => x >>> 0).join(' ')); return orig && orig(...a); };
}
// The encoder's output: audio_encode_frame_callback(ptr, len, media, handle);
// the worker writes media packets to the audio websocket as they are
// (Po.sendWasm), others as commands.
z.ctx.audio_encode_frame_callback = (ptr, len, media, handle) => sent.push({ t_ms: z.clock.perf, media: !!media, data: Buffer.from(M.HEAPU8.slice(ptr, ptr + len)).toString('hex') });
if (process.env.DEBUG_ENC) {
  const str = (p, n) => { try { return n ? Buffer.from(M.HEAPU8.slice(p, p + n)).toString() : M.UTF8ToString(p); } catch { return String(p); } };
  z.ctx.wcl_trace_log = (p, n) => console.log('[trace]', str(p, n).slice(0, 200));
  const A = z.ctx.AudioWasmAdapter || (z.ctx.AudioWasmAdapter = {});
  A.onMonitorLogWASM = (p, n) => console.log('[monitor]', str(p, n).slice(0, 200));
  A.onGlobalTracingLogWASM = (a, b, c, d) => console.log('[tracing]', a, str(b, 0).slice(0, 160), c, d);
  A.onAudioEventWASM = (a, b, c) => console.log('[event]', a, b, c);
  A.onSenderStatsLogWASM = (...a) => console.log('[sender]', a.join(' '));
}

// encode: (ssrc, meeting number, meeting id, config ptr/len, aec, encode, ?, 1, ?)
const aec = process.env.AEC !== '0';
const h = api.init(ssrc, String(session.meeting_number), session.conf_id || '', 0, 0, aec, true, true, 1, false);
if (!h) throw new Error('_Audio_Init (encode) returned 0');
api.setEncryption(h, process.env.NOENC ? 0 : 1);
const keyPkt = new Uint8Array(44); keyPkt[0] = 102; keyPkt[4] = 2; keyPkt[8] = 32; keyPkt.set(hex(meetingKey.data).subarray(0, 32), 12);
const rcKey = api.feed(h, 0, keyPkt, keyPkt.length);
const nonce = hex(self.data);
let rcCooker = withBytes(nonce, (p) => api.addCooker(h, session.user_id, p, nonce.length));
if (rcCooker !== 0) {
  // The encode handle doesn't take the key packet: set key and nonce directly
  // (the SDK's breakout-room path does the same).
  const key = hex(meetingKey.data).subarray(0, 32);
  const rcDirect = withBytes(key, (p) => api.setKeyDirect(h, p, key.length, Number(process.env.KEYTYPE || 1)));
  rcCooker = withBytes(nonce, (p) => api.addRosterDirect(h, session.user_id, p, nonce.length));
  if (process.env.DEBUG_ENC) console.log('direct key', rcDirect, 'roster', rcCooker);
}
const rcMute = M.cwrap('_MuteUnmuteState', 'number', ['number', 'number'])(h, 1);
const rcConn = M.cwrap('_Change_Connect_Type', 'number', ['number', 'number'])(h, 2);
if (process.env.DEBUG_ENC) console.log('rc key', rcKey, 'cooker', rcCooker, 'mute', rcMute, 'conn', rcConn);
const deliver = M.cwrap('_Deliver_Recorded_Data', 'number', ['number', 'number', 'number', 'number', 'number', 'number']);
const smooth = M.cwrap('_Smooth_Send_For_Qos', 'number', ['number']);
const preAec = M.cwrap('_Put_Pre_Aec_Data', 'number', ['number', 'number', 'number', 'number', 'number', 'number']);
const heartbeat = M.cwrap('_Heartbeat', 'number', ['number']);

phase = 'media';
const RATE = 48000, N = RATE / 100;
const buf = M._malloc(4 * N);
const ticks = Math.round(Number(secondsArg) * 100);
for (let k = 0; k < ticks; k++) {
  const pcm = M.HEAPF32.subarray(buf / 4, buf / 4 + N);
  for (let i = 0; i < N; i++) pcm[i] = 0.25 * Math.sin((2 * Math.PI * 440 * (k * N + i)) / RATE);
  if (aec) { // far-end (speaker) reference for the echo canceller: silence
    const far = M._malloc(4 * N); M.HEAPF32.fill(0, far / 4, far / 4 + N);
    preAec(h, far, RATE, 1, N, 1); M._free(far);
  }
  if (k % 100 === 0) heartbeat(h);
  const rd = deliver(h, buf, N, 0, RATE, 1);
  const rs = smooth(h);
  if (process.env.DEBUG_ENC && k < 3) console.log('deliver', rd, 'smooth', rs);
  z.advance(10);
}
for (let k = 0; k < 20; k++) { smooth(h); z.advance(10); }
fs.writeFileSync(outPath, sent.map((s) => JSON.stringify(s)).join('\n'));
if (process.env.TRACE) fs.writeFileSync(process.env.TRACE, JSON.stringify(Object.fromEntries(Object.entries(tracePhases).map(([k, m]) => [k, [...m].sort((a, b) => b[1] - a[1])]))));
const hist = {}; for (const s of sent) { const k = s.data.slice(0, 2) + '/' + s.data.length / 2; hist[k] = (hist[k] || 0) + 1; }
console.log(`ssrc ${ssrc.toString(16)}: ${sent.length} packets sent in ${ticks * 10} ms ${JSON.stringify(hist)} -> ${outPath}`);
