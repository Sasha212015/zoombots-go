// Loads Zoom's Meeting SDK audio worker glue + wasm inside a Node vm context
// that pretends to be a DedicatedWorker, with a virtual clock we control.
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { webcrypto } from 'node:crypto';

export async function loadZoomAudio({ avDir, glue = 'audio_simd.min.js', wasm = 'audio.simd.wasm', verbose = false, WebAssembly: WA = WebAssembly } = {}) {
  // Worker code fires async browser-only work (logging, caches); don't let a
  // rejected promise there kill the replay.
  if (!process.listenerCount('unhandledRejection')) {
    process.on('unhandledRejection', (e) => { if (verbose) console.error('[zoom] unhandled rejection:', e?.message ?? e); });
  }
  const wasmBytes = fs.readFileSync(path.join(avDir, wasm));
  const glueSrc = fs.readFileSync(path.join(avDir, glue), 'utf8');

  const clock = { now: 1_700_000_000_000, perf: 0 };
  const listeners = new Map();
  const timers = [];
  const posted = [];
  const hooks = { frame: null, log: verbose ? (...a) => console.error('[zoom]', ...a) : () => {} };

  const ctx = {
    console: verbose ? console : { log() {}, info() {}, warn() {}, error() {}, debug() {}, trace() {} },
    WebAssembly: WA, Atomics, SharedArrayBuffer, TextDecoder, TextEncoder, URL, Blob,
    Uint8Array, Int8Array, Uint16Array, Int16Array, Uint32Array, Int32Array, Float32Array, Float64Array,
    BigInt64Array, BigUint64Array, DataView, ArrayBuffer, Promise, Error, Math, JSON,
    crypto: webcrypto,
    navigator: { userAgent: 'Mozilla/5.0 (Macintosh) Chrome/130.0.0.0', hardwareConcurrency: 4, platform: 'MacIntel', language: 'en-US' },
    location: { href: 'https://example.invalid/lib/av/' + glue, origin: 'https://example.invalid', protocol: 'https:' },
    performance: { now: () => clock.perf, timeOrigin: 0, mark() {}, measure() {} },
    setTimeout: (fn, ms, ...a) => { timers.push({ fn, a, at: clock.perf + (ms || 0), every: 0 }); return timers.length; },
    setInterval: (fn, ms, ...a) => { timers.push({ fn, a, at: clock.perf + (ms || 0), every: ms || 1 }); return timers.length; },
    clearTimeout: (id) => { if (timers[id - 1]) timers[id - 1].dead = true; },
    clearInterval: (id) => { if (timers[id - 1]) timers[id - 1].dead = true; },
    queueMicrotask,
    importScripts() {},
    fetch: async () => { throw new Error('fetch disabled in harness'); },
    XMLHttpRequest: class { open() {} send() { throw new Error('xhr disabled'); } },
    WebSocket: class { constructor() { throw new Error('websocket disabled'); } },
    MessageChannel: class { constructor() { this.port1 = { postMessage() {}, close() {} }; this.port2 = { postMessage() {}, close() {} }; } },
    // Cache Storage stub (the video worker's timers touch it); always a cache miss.
    caches: { open: async () => ({ match: async () => undefined, put: async () => {}, delete: async () => false, keys: async () => [] }), match: async () => undefined, keys: async () => [], delete: async () => false, has: async () => false },
    addEventListener: (t, f) => { if (!listeners.has(t)) listeners.set(t, new Set()); listeners.get(t).add(f); },
    removeEventListener: (t, f) => listeners.get(t)?.delete(f),
    postMessage: (msg) => {
      posted.push(msg);
      if (msg && msg.status === 30) {
        // worker asks main thread to download the wasm: reply with local bytes
        const buf = wasmBytes.buffer.slice(wasmBytes.byteOffset, wasmBytes.byteOffset + wasmBytes.byteLength);
        queueMicrotask(() => dispatch('message', { data: { command: 'DOWNLOAD_WASM_FROM_MAIN_THREAD_OK', data: buf } }));
      }
    },
    // values the main thread normally injects before loading the worker
    wasmUrl: wasm,
    isZoomWasm32Bit: false,
    shouldLimitWasmMemoryWithoutSAB: false,
  };
  function dispatch(type, ev) { for (const f of [...(listeners.get(type) || [])]) f(ev); }
  ctx.self = ctx; ctx.globalThis = ctx;

  // Virtual Date so the jitter buffer / timestamps follow our clock.
  const RealDate = Date;
  class VDate extends RealDate { constructor(...a) { a.length ? super(...a) : super(clock.now); } static now() { return clock.now; } }
  ctx.Date = VDate;

  vm.createContext(ctx);
  let ready;
  const readyP = new Promise((r) => (ready = r));
  // Wrap onWasmModuleReady after the glue defines it.
  vm.runInContext(glueSrc + '\n;var __orig=self.onWasmModuleReady; self.onWasmModuleReady=function(){ try{ __orig&&__orig(); }catch(e){ self.__readyErr=e } self.__harnessReady(); };', ctx, { filename: glue });
  ctx.__harnessReady = () => ready();
  await Promise.race([readyP, new Promise((_, rej) => setTimeout(() => rej(new Error('wasm did not become ready; posted=' + JSON.stringify(posted.slice(-5)))), 15000))]);
  if (ctx.__readyErr) hooks.log('onWasmModuleReady threw (ignored):', ctx.__readyErr?.message);

  const M = ctx.Module;
  // Replace JS callbacks the wasm invokes via ASM_CONSTS.
  ctx.frame_callback = (ptr, samples, a, b, c, sampleHz, channels) => {
    const f32 = new Float32Array(M.HEAPF32.buffer, ptr, samples * channels).slice();
    hooks.frame?.({ pcm: f32, samples, channels, sampleHz, extra: [a, b, c] });
  };
  for (const n of ['send_data', 'SAVE_IV', 'audio_encode_frame_callback', 'update_play_time', 'mesh_recv_audio_data',
    'network_quality_callback', 'pump_rtp_data', 'responseAudioQosData', 'sampleRateLog', 'reportSenderNTPTime', 'get_edition']) {
    ctx[n] = (...a) => hooks.log('cb', n, ...a);
  }
  ctx.LOG_OUT = ctx.wcl_trace_log = ctx.COMMIT_PRINT = (p, l) => hooks.log('wasm:', M.UTF8ToString(p, l));

  const api = {
    init: M.cwrap('_Audio_Init', 'number', ['number', 'string', 'string', 'number', 'number', 'boolean', 'boolean', 'boolean', 'number', 'boolean']),
    feed: M.cwrap('_Audio_Try_Analysis', 'number', ['number', 'number', 'array', 'number']),
    mix: M.cwrap('_Get_Mixed_Audio', 'number', ['number', 'number', 'number', 'number', 'number']),
    addCooker: M.cwrap('_Add_Cooker_info', 'number', ['number', 'number', 'number', 'number']),
    setEncryption: M.cwrap('_Audio_Set_Data_Encryption', 'number', ['number', 'number']),
    setKeyDirect: M.cwrap('_Set_Audio_Encryption_Key_Directly', 'number', ['number', 'number', 'number', 'number']),
    addRosterDirect: M.cwrap('_Add_Roster_Info_Directly', 'number', ['number', 'number', 'number', 'number']),
    multiView: M.cwrap('_setMultiViewFlag', 'number', ['number', 'boolean']),
    nack: M.cwrap('_request_nack_t_periodically_for_qos', 'number', ['number']),
  };
  const withBytes = (bytes, fn) => { const p = M._malloc(bytes.length || 1); M.HEAPU8.set(bytes, p); try { return fn(p); } finally { M._free(p); } };

  function runTimers() {
    for (const t of timers) {
      while (!t.dead && t.at <= clock.perf) {
        try { t.fn(...t.a); } catch (e) { hooks.log('timer err', e.message); }
        if (t.every) t.at += t.every; else t.dead = true;
      }
    }
  }

  return {
    ctx, M, api, hooks, clock, posted, withBytes,
    advance(ms) { clock.now += ms; clock.perf += ms; runTimers(); },
  };
}
