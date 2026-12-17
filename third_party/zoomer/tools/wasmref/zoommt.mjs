// Loads one of Zoom's multi-threaded worker glues (e.g. video_share_mtsimd.min.js
// + video.mtsimd.wasm) in a Node vm context that looks like a DedicatedWorker,
// with Emscripten pthreads backed by Node worker_threads (see pthread_boot.mjs).
//
// Unlike zoomwasm.mjs the clock is real: the pthreads run concurrently and
// keep their own time, so replays have to be paced in real time.
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { Worker as NodeWorker, MessageChannel, MessagePort } from 'node:worker_threads';
import { webcrypto } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { traceWasm, traceLayout, RING } from './tracewasm.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));

// Reads the limits of the wasm's imported memory (pages).
function memoryImportLimits(buf) {
  let pos = 8; const u = () => { let r = 0, sh = 0, b; do { b = buf[pos++]; r += (b & 0x7f) * 2 ** sh; sh += 7; } while (b & 0x80); return r; };
  const str = () => { const n = u(); pos += n; };
  while (pos < buf.length) {
    const id = buf[pos++]; const size = u(); const end = pos + size;
    if (id === 2) {
      const n = u();
      for (let i = 0; i < n; i++) { str(); str(); const k = buf[pos++];
        if (k === 0) u(); else if (k === 1) { pos++; const fl = u(); u(); if (fl & 1) u(); } else if (k === 2) { const fl = u(); const initial = u(); const maximum = fl & 1 ? u() : undefined; return { initial, maximum, shared: !!(fl & 2) }; } else if (k === 3) pos += 2; }
    }
    pos = end;
  }
  throw new Error('wasm imports no memory');
}

// trace: { funcs, rows } with an instrumented wasm counts function entries per
// thread into a shared Int32Array (row 0 = this worker, row n = pthread n).
export async function loadZoomMT({ avDir, glue = 'video_share_mtsimd.min.js', wasm = 'video.mtsimd.wasm', verbose = false, threadHooks = [], onThreadMessage = () => {}, trace = null } = {}) {
  const traceL = trace && traceLayout(trace.funcs, trace.rows || 16);
  const traceSab = trace ? new SharedArrayBuffer(traceL.bytes) : null;
  if (!process.listenerCount('unhandledRejection')) {
    process.on('unhandledRejection', (e) => { if (verbose) console.error('[zoom] unhandled rejection:', e?.message ?? e); });
  }
  const wasmBytes = fs.readFileSync(path.join(avDir, wasm));
  const glueSrc = fs.readFileSync(path.join(avDir, glue), 'utf8');
  const log = verbose ? (...a) => console.error('[zoom]', ...a) : () => {};
  const listeners = new Map();
  const posted = [];
  const blobs = {}; let blobSeq = 0;
  const workers = [];

  // Blob/URL that remember their text, so a Worker made from a blob: URL can
  // be started with the script source.
  class HBlob { constructor(parts = [], opts = {}) { this.parts = parts; this.type = opts.type || ''; } text() { return Promise.resolve(this._text()); } _text() { return this.parts.map((p) => (p instanceof HBlob ? p._text() : typeof p === 'string' ? p : Buffer.from(p.buffer ?? p).toString())).join(''); } get size() { return this._text().length; } }
  const HURL = class extends URL {};
  HURL.createObjectURL = (b) => { const u = `blob:harness/${++blobSeq}`; blobs[u] = b instanceof HBlob ? b._text() : String(b); return u; };
  HURL.revokeObjectURL = () => {};

  class HWorker {
    constructor(url, opts = {}) {
      const src = blobs[url];
      if (src === undefined) throw new Error('Worker: only blob: URLs from the glue are supported, got ' + url);
      this.name = opts.name || 'worker';
      this.listeners = new Map(); this.onmessage = null; this.onerror = null;
      this.w = new NodeWorker(path.join(here, 'pthread_boot.mjs'), { workerData: { src, blobs, name: `${this.name}#${workers.length}`, verbose, hooks: threadHooks, trace: trace && { sab: traceSab, row: workers.length + 1, funcs: trace.funcs, rows: trace.rows || 16 } } });
      this.w.on('message', (data) => {
        if (process.env.DEBUG_MT) console.error('[mt] thread->main', data?.cmd ?? JSON.stringify(data).slice(0, 80));
        if (data?.cmd === '__error') { log('thread error:', data.error); return; }
        if (data?.cmd === '__hook' || data?.__bytes || data?.cmd === 'wcl_trace_log' || data?.cmd === 'addMonitorLog') { try { onThreadMessage(data, this); } catch (e) { log('onThreadMessage threw', e.message); } if (data.cmd === '__hook') return; }
        const ev = { data, target: this };
        try { this.onmessage?.(ev); for (const f of [...(this.listeners.get('message') || [])]) f(ev); } catch (e) { log('main handler threw for', data?.cmd, e?.stack || e); }
      });
      this.w.on('error', (e) => { log('worker error', e?.stack || e); this.onerror?.(e); });
      this.w.unref();
      workers.push(this);
    }
    postMessage(msg, transfer) {
      if (process.env.DEBUG_MT) console.error('[mt] main->thread', msg?.cmd, Object.keys(msg || {}).join(','), msg?.cmd === 'run' ? `start_routine=${msg.start_routine} arg=${msg.arg}` : '');
      try { this.w.postMessage(msg, (transfer || []).filter((t) => t instanceof MessagePort || t instanceof ArrayBuffer)); }
      catch (e) { log('postMessage to thread failed', msg?.cmd, e.message); }
    }
    addEventListener(t, f) { if (!this.listeners.has(t)) this.listeners.set(t, new Set()); this.listeners.get(t).add(f); }
    removeEventListener(t, f) { this.listeners.get(t)?.delete(f); }
    terminate() { this.w.terminate(); }
  }

  const ctx = {
    WebAssembly: trace ? traceWasm(traceSab, 0, trace.funcs, trace.rows || 16) : WebAssembly,
    console: verbose ? console : { log() {}, info() {}, warn() {}, error() {}, debug() {}, trace() {} },
    Atomics, SharedArrayBuffer, TextDecoder, TextEncoder, URL: HURL, Blob: HBlob, Worker: HWorker,
    Uint8Array, Int8Array, Uint16Array, Int16Array, Uint32Array, Int32Array, Float32Array, Float64Array, Uint8ClampedArray,
    BigInt64Array, BigUint64Array, DataView, ArrayBuffer, Promise, Error, Math, JSON, Date, MessageChannel, MessagePort,
    crypto: webcrypto,
    name: '',
    WorkerGlobalScope: function WorkerGlobalScope() {},
    navigator: { userAgent: 'Mozilla/5.0 (Macintosh) Chrome/130.0.0.0', hardwareConcurrency: 8, platform: 'MacIntel', language: 'en-US' },
    location: { href: 'https://example.invalid/lib/av/' + glue, origin: 'https://example.invalid', protocol: 'https:' },
    performance: { now: () => performance.now(), timeOrigin: performance.timeOrigin, mark() {}, measure() {} },
    setTimeout, setInterval, clearTimeout, clearInterval, queueMicrotask,
    importScripts: (...urls) => { for (const u of urls) { const src = blobs[u]; if (src === undefined) throw new Error('importScripts: unknown ' + u); vm.runInContext(src, ctx, { filename: u }); } },
    fetch: async () => { throw new Error('fetch disabled in harness'); },
    XMLHttpRequest: class { open() {} send() { throw new Error('xhr disabled'); } },
    WebSocket: class { constructor() { throw new Error('websocket disabled'); } },
    caches: { open: async () => ({ match: async () => undefined, put: async () => {}, delete: async () => false, keys: async () => [] }), match: async () => undefined, keys: async () => [], delete: async () => false, has: async () => false },
    addEventListener: (t, f) => { if (!listeners.has(t)) listeners.set(t, new Set()); listeners.get(t).add(f); },
    removeEventListener: (t, f) => listeners.get(t)?.delete(f),
    postMessage: (msg) => {
      posted.push(msg);
      if (msg && msg.status === 'WFMO') {
        // the page creates the shared memory the wasm imports
        const lim = memoryImportLimits(wasmBytes);
        const mem = new WebAssembly.Memory({ initial: lim.initial, maximum: lim.maximum ?? 65536, shared: true });
        queueMicrotask(() => dispatch('message', { data: { command: 'wasmMemory', data: mem } }));
      }
      if (msg && msg.status === 30) {
        const buf = wasmBytes.buffer.slice(wasmBytes.byteOffset, wasmBytes.byteOffset + wasmBytes.byteLength);
        queueMicrotask(() => dispatch('message', { data: { command: 'DOWNLOAD_WASM_FROM_MAIN_THREAD_OK', data: buf } }));
      }
    },
    wasmUrl: wasm,
    isZoomWasm32Bit: false,
    shouldLimitWasmMemoryWithoutSAB: false,
  };
  function dispatch(type, ev) { for (const f of [...(listeners.get(type) || [])]) f(ev); }
  ctx.self = ctx; ctx.globalThis = ctx;

  vm.createContext(ctx);
  let ready;
  const readyP = new Promise((r) => (ready = r));
  vm.runInContext(glueSrc + '\n;var __orig=self.onWasmModuleReady; self.onWasmModuleReady=function(){ try{ __orig&&__orig(); }catch(e){ self.__readyErr=e } self.__harnessReady(); };', ctx, { filename: glue });
  ctx.__harnessReady = () => ready();
  await Promise.race([readyP, new Promise((_, rej) => setTimeout(() => rej(new Error('wasm did not become ready; posted=' + JSON.stringify(posted.slice(-5)))), 30000))]);
  if (ctx.__readyErr) log('onWasmModuleReady threw (ignored):', ctx.__readyErr?.message);
  const M = ctx.Module;
  // Pthreads proxy work to this (main) thread through its mailbox, e.g. the share
  // decoder's EM_ASM logs with emscripten_asm_const_int_sync_on_main_thread, and
  // block until it runs. The postMessage wake-up for that doesn't reliably reach
  // us, so drain the mailbox periodically ourselves.
  const mailbox = setInterval(() => { try { vm.runInContext('typeof checkMailbox=="function"&&checkMailbox()', ctx); } catch (e) { log('checkMailbox threw', e?.message); } }, 2);
  mailbox.unref();
  const withBytes = (bytes, fn) => { const p = M._malloc(bytes.length || 1); M.HEAPU8.set(bytes, p); try { return fn(p); } finally { M._free(p); } };
  const run = (code) => vm.runInContext(code, ctx);
  const traceCounts = (row) => traceSab && traceL.counts(traceSab, row);
  // last functions entered by a thread, oldest first
  const traceRing = (row) => { if (!traceSab) return null; const r = traceL.ring(traceSab, row); const n = r[RING]; const out = []; for (let k = Math.max(0, n - RING); k < n; k++) out.push(r[k % RING]); return out; };
  return { ctx, M, posted, withBytes, run, workers, traceCounts, traceRing, close() { clearInterval(mailbox); for (const w of workers) w.terminate(); } };
}
