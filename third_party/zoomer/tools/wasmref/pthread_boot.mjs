// Runs one Emscripten pthread of Zoom's multi-threaded worker glue inside a
// Node worker_thread, in a vm context that looks like a DedicatedWorker named
// "em-pthread". Started by zoommt.mjs; messages are relayed through parentPort.
import vm from 'node:vm';
import fs from 'node:fs';
import { parentPort, workerData } from 'node:worker_threads';
import { webcrypto } from 'node:crypto';
import { traceWasm, binTraceWasm } from './tracewasm.mjs';

const { src, blobs, name, verbose, hooks: hookNames, trace } = workerData;
const listeners = new Map();
const log = verbose ? (...a) => console.error(`[${name}]`, ...a) : () => {};
const ctx = {
  WebAssembly: process.env.BINTRACE ? binTraceWasm(process.env.BINTRACE, name.replace(/[^\w]/g, '_')) : trace ? traceWasm(trace.sab, trace.row, trace.funcs, trace.rows) : WebAssembly,
  // Synchronous: a pthread busy in wasm never returns to its event loop, so
  // Node's async worker console would never flush.
  console: (verbose || process.env.THREAD_LOG) ? Object.fromEntries(['log', 'info', 'warn', 'error', 'debug', 'trace'].map((k) => [k, (...a) => fs.writeSync(2, `[${name}] ${a.map((x) => (typeof x === 'string' ? x : String(x))).join(' ')}\n`)])) : { log() {}, info() {}, warn() {}, error() {}, debug() {}, trace() {} },
  Atomics, SharedArrayBuffer, TextDecoder, TextEncoder, URL,
  Uint8Array, Int8Array, Uint16Array, Int16Array, Uint32Array, Int32Array, Float32Array, Float64Array, Uint8ClampedArray,
  BigInt64Array, BigUint64Array, DataView, ArrayBuffer, Promise, Error, Math, JSON, Date, MessageChannel, MessagePort,
  crypto: webcrypto,
  name,
  WorkerGlobalScope: function WorkerGlobalScope() {},
  navigator: { userAgent: 'Mozilla/5.0 (Macintosh) Chrome/130.0.0.0', hardwareConcurrency: 4, platform: 'MacIntel', language: 'en-US' },
  location: { href: 'https://example.invalid/lib/av/pthread.js', origin: 'https://example.invalid', protocol: 'https:' },
  performance: { now: () => performance.now(), timeOrigin: performance.timeOrigin, mark() {}, measure() {} },
  setTimeout, setInterval, clearTimeout, clearInterval, queueMicrotask,
  importScripts: (...urls) => { for (const u of urls) { const s = blobs[u]; if (s === undefined) throw new Error('importScripts: unknown ' + u); vm.runInContext(s, ctx, { filename: u }); } },
  fetch: async () => { throw new Error('fetch disabled in harness'); },
  caches: { open: async () => ({ match: async () => undefined, put: async () => {}, delete: async () => false, keys: async () => [] }) },
  addEventListener: (t, f) => { if (!listeners.has(t)) listeners.set(t, new Set()); listeners.get(t).add(f); },
  removeEventListener: (t, f) => listeners.get(t)?.delete(f),
  close: () => process.exit(0),
};
ctx.self = ctx; ctx.globalThis = ctx;

// Messages that point into wasm memory carry only a pointer; copy the bytes
// here, before the decoder reuses its buffer.
const copyFields = { sharing_decode_render: ['data', 'data_len'], decoded: ['yuvdataptr', 'yuvlength'], Send_Data: ['ptr', 'len'] };
ctx.postMessage = (msg, transfer) => {
  const f = msg && copyFields[msg.cmd];
  if (f && ctx.wasmMemory) {
    const ptr = msg[f[0]] >>> 0, len = msg[f[1]] >>> 0;
    msg = { ...msg, __bytes: new Uint8Array(ctx.wasmMemory.buffer, ptr, len).slice() };
  }
  try { parentPort.postMessage(msg, transfer?.filter((t) => t instanceof MessagePort || t instanceof ArrayBuffer)); }
  catch (e) { log('postMessage failed', msg?.cmd, e.message); }
};
// Callbacks named by the caller are forwarded to the main thread as {cmd:'__hook'}.
for (const n of hookNames || []) ctx[n] = (...args) => ctx.postMessage({ cmd: '__hook', name: n, args });

parentPort.on('message', (data) => {
  if (process.env.DEBUG_MT) console.error(`[mt ${name}] got`, data?.cmd, 'onmessage', typeof ctx.onmessage, 'listeners', listeners.get('message')?.size || 0);
  if (data && data.cmd === 'load' && data.wasmMemory) ctx.wasmMemory = data.wasmMemory;
  const ev = { data };
  try {
    if (typeof ctx.onmessage === 'function') ctx.onmessage(ev);
    for (const f of [...(listeners.get('message') || [])]) f(ev);
  } catch (e) { log('handler threw', data?.cmd, e?.stack || e); parentPort.postMessage({ cmd: '__error', error: String(e?.stack || e) }); }
});
process.on('uncaughtException', (e) => { log('uncaught', e?.stack || e); parentPort.postMessage({ cmd: '__error', error: String(e?.stack || e) }); });
vm.createContext(ctx);
vm.runInContext(src, ctx, { filename: name });
// The pthread script grabs wasmMemory into its own scope variable; mirror it for copies.
const origOn = ctx.onmessage;
if (origOn) ctx.onmessage = (ev) => { if (ev.data?.wasmMemory) ctx.wasmMemory = ev.data.wasmMemory; return origOn(ev); };

