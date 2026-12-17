// Instruments a wasm module for call tracing without shifting any indices:
// every defined function starts with  i32.const <funcIndex>; call <hookImport>
// where hookImport is an existing (i32) -> void import. Point the hook's JS
// side at a recorder, run, then list hits with  wasmdis.mjs --trace.
//   node wasminstr.mjs in.wasm out.wasm <hookImportName>
// For video.simd.wasm, Set_Share_Mode works (JS side: Set_Share_Mode_js; real
// calls pass 0/1, function indices are >= 109).
import fs from 'node:fs';

const [inp, outp, hookName] = process.argv.slice(2);
const buf = fs.readFileSync(inp);
let pos = 8;
const u = () => { let r = 0, s = 0, b; do { b = buf[pos++]; r |= (b & 0x7f) << s; s += 7; } while (b & 0x80); return r >>> 0; };
const str = () => { const n = u(); const s = buf.toString('utf8', pos, pos + n); pos += n; return s; };
const leb = (v) => { const o = []; do { let b = v & 0x7f; v >>>= 7; if (v) b |= 0x80; o.push(b); } while (v); return Buffer.from(o); };
const sleb = (v) => { const o = []; for (;;) { const b = v & 0x7f; v >>= 7; if ((v === 0 && !(b & 0x40)) || (v === -1 && (b & 0x40))) { o.push(b); break; } o.push(b | 0x80); } return Buffer.from(o); };

let nImportFuncs = 0, hookIdx = -1;
const out = [buf.subarray(0, 8)];
while (pos < buf.length) {
  const secStart = pos; const id = buf[pos++]; const size = u(); const bodyStart = pos; const end = pos + size;
  if (id === 2) {
    const n = u();
    for (let i = 0; i < n; i++) { const m = str(), f = str(), k = buf[pos++]; if (k === 0) { u(); if (f === hookName) hookIdx = nImportFuncs; nImportFuncs++; } else if (k === 1) { pos++; const fl = u(); u(); if (fl & 1) u(); } else if (k === 2) { const fl = u(); u(); if (fl & 1) u(); } else if (k === 3) pos += 2; }
    if (hookIdx < 0) throw new Error('hook import not found');
  }
  if (id === 10) {
    const n = u(); const parts = [leb(n)];
    for (let i = 0; i < n; i++) {
      const sz = u(); const bStart = pos; const bEnd = pos + sz;
      const nl = u(); for (let j = 0; j < nl; j++) { u(); pos++; }
      const localsEnd = pos;
      const inject = Buffer.concat([Buffer.from([0x41]), sleb(nImportFuncs + i), Buffer.from([0x10]), leb(hookIdx)]);
      const body = Buffer.concat([buf.subarray(bStart, localsEnd), inject, buf.subarray(localsEnd, bEnd)]);
      parts.push(leb(body.length), body); pos = bEnd;
    }
    const content = Buffer.concat(parts);
    out.push(Buffer.from([10]), leb(content.length), content);
  } else out.push(buf.subarray(secStart, end));
  pos = end;
}
fs.writeFileSync(outp, Buffer.concat(out));
console.log('hook import index', hookIdx, 'imported funcs', nImportFuncs);
