// Instruments a wasm for CABAC bin tracing without shifting any indices.
// Functions in [lo, hi] start with  i32.const <funcIndex>; call <hook>, and the
// CABAC decision function (params: engine, stream, context pointer; result in
// local `resLocal` at its end) reports  ~(ctx << 1)  on entry and
// ~((bin << 1) | 1)  just before it returns. With tracewasm.mjs binTraceWasm() the hook writes
// one int32 per event to a file: >= 0 a function entry, < 0 a decision.
//   node bininstr.mjs in.wasm out.wasm <hookImport> <decisionFunc> <ctxLocal> <resLocal> <lo> <hi>
// video.mtsimd.wasm (SDK 6.10.0): Set_Share_Mode 11079 2 5 10600 12400
import fs from 'node:fs';

const [inp, outp, hookName, decArg, ctxArg, resArg, loArg, hiArg] = process.argv.slice(2);
const dec = +decArg, ctxL = +ctxArg, resL = +resArg, lo = +loArg, hi = +hiArg;
const buf = fs.readFileSync(inp);
let pos = 8;
const u = () => { let r = 0, s = 0, b; do { b = buf[pos++]; r |= (b & 0x7f) << s; s += 7; } while (b & 0x80); return r >>> 0; };
const str = () => { const n = u(); const s = buf.toString('utf8', pos, pos + n); pos += n; return s; };
const leb = (v) => { const o = []; do { let b = v & 0x7f; v >>>= 7; if (v) b |= 0x80; o.push(b); } while (v); return Buffer.from(o); };
const sleb = (v) => { const o = []; for (;;) { const b = v & 0x7f; v >>= 7; if ((v === 0 && !(b & 0x40)) || (v === -1 && (b & 0x40))) { o.push(b); break; } o.push(b | 0x80); } return Buffer.from(o); };

let nImportFuncs = 0, hookIdx = -1;
const out = [buf.subarray(0, 8)];
while (pos < buf.length) {
  const secStart = pos; const id = buf[pos++]; const size = u(); const end = pos + size;
  if (id === 2) {
    const n = u();
    for (let i = 0; i < n; i++) { const m = str(), f = str(), k = buf[pos++]; if (k === 0) { u(); if (f === hookName) hookIdx = nImportFuncs; nImportFuncs++; } else if (k === 1) { pos++; const fl = u(); u(); if (fl & 1) u(); } else if (k === 2) { const fl = u(); u(); if (fl & 1) u(); } else if (k === 3) pos += 2; }
    if (hookIdx < 0) throw new Error('hook import not found');
  }
  if (id === 10) {
    const n = u(); const parts = [leb(n)];
    for (let i = 0; i < n; i++) {
      const fi = nImportFuncs + i;
      const sz = u(); const bStart = pos; const bEnd = pos + sz;
      const nl = u(); for (let j = 0; j < nl; j++) { u(); pos++; }
      const localsEnd = pos;
      const call = Buffer.from([0x10, ...leb(hookIdx)]);
      let entry = fi >= lo && fi <= hi ? Buffer.concat([Buffer.from([0x41]), sleb(fi), call]) : Buffer.alloc(0);
      // the decision function reuses its context local, so report it on entry
      if (fi === dec) entry = Buffer.concat([entry, Buffer.from([0x20, ...leb(ctxL), 0x41, 1, 0x74, 0x41, 0x7f, 0x73]), call]);
      let tail = buf.subarray(localsEnd, bEnd);
      if (fi === dec) {
        if (tail[tail.length - 1] !== 0x0b) throw new Error('decision function does not end with end');
        const report = Buffer.concat([Buffer.from([0x20, ...leb(resL), 0x41, 1, 0x74, 0x41, 1, 0x72, 0x41, 0x7f, 0x73]), call]);
        tail = Buffer.concat([tail.subarray(0, -1), report, Buffer.from([0x0b])]);
      }
      const body = Buffer.concat([buf.subarray(bStart, localsEnd), entry, tail]);
      parts.push(leb(body.length), body); pos = bEnd;
    }
    const content = Buffer.concat(parts);
    out.push(Buffer.from([10]), leb(content.length), content);
  } else out.push(buf.subarray(secStart, end));
  pos = end;
}
fs.writeFileSync(outp, Buffer.concat(out));
console.log('hook import index', hookIdx, 'imported funcs', nImportFuncs);
