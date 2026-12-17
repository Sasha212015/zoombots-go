// Minimal wasm disassembler for reading Zoom's engine (no wabt needed).
//   node wasmdis.mjs <file.wasm> <exportName | #funcIndex | @tableIndex> [callDepth]
//   node wasmdis.mjs <file.wasm> --grep <regex>            instructions matching regex, per function
//   node wasmdis.mjs <file.wasm> --callers <regex> [depth]  static callers of functions matching regex
//   node wasmdis.mjs <file.wasm> --trace <trace.json> <phase>  functions hit in a wasminstr.mjs trace
// Call targets are named from imports/exports; i32.const values pointing at C
// strings in data segments are annotated.
import fs from 'node:fs';

const buf = fs.readFileSync(process.argv[2]);
let pos = 8;
const u = () => { let r = 0, s = 0, b; do { b = buf[pos++]; r |= (b & 0x7f) << s; s += 7; } while (b & 0x80); return r >>> 0; };
const sl = (bits = 32) => { let r = 0n, s = 0n, b; do { b = buf[pos++]; r |= BigInt(b & 0x7f) << s; s += 7n; } while (b & 0x80); if (s < BigInt(bits) && (b & 0x40)) r |= -1n << s; return bits === 32 ? Number(BigInt.asIntN(32, r)) : BigInt.asIntN(64, r); };
const str = () => { const n = u(); const s = buf.toString('utf8', pos, pos + n); pos += n; return s; };

const elems = []; const names = new Map(); let nImportFuncs = 0; const funcTypes = []; const bodies = []; const data = [];
while (pos < buf.length) {
  const id = buf[pos++]; const size = u(); const end = pos + size;
  if (id === 2) { const n = u(); for (let i = 0; i < n; i++) { const m = str(), f = str(), k = buf[pos++]; if (k === 0) { u(); names.set(nImportFuncs++, `import:${f}`); } else if (k === 1) { pos++; const fl = u(); u(); if (fl & 1) u(); } else if (k === 2) { const fl = u(); u(); if (fl & 1) u(); } else if (k === 3) { pos += 2; } } }
  else if (id === 3) { const n = u(); for (let i = 0; i < n; i++) funcTypes.push(u()); }
  else if (id === 7) { const n = u(); for (let i = 0; i < n; i++) { const f = str(), k = buf[pos++], idx = u(); if (k === 0) names.set(idx, f); } }
  else if (id === 10) { const n = u(); for (let i = 0; i < n; i++) { const sz = u(); bodies.push([pos, pos + sz]); pos += sz; } }
  else if (id === 9) { const n = u(); for (let i = 0; i < n; i++) { const fl = u(); if (fl !== 0) { console.error('elem flag', fl); break; } pos++; const off = sl(); pos++; const m = u(); for (let j = 0; j < m; j++) elems[off + j] = u(); } }
  else if (id === 11) { const n = u(); for (let i = 0; i < n; i++) { const fl = u(); let off = 0; if (fl === 0 || fl === 2) { if (fl === 2) u(); const op = buf[pos++]; off = sl(); pos++; } const sz = u(); data.push([off, pos, sz]); pos += sz; } }
  else if (id === 0) { const nm = str(); if (nm === 'name') { while (pos < end) { const sid = buf[pos++], ss = u(), se = pos + ss; if (sid === 1) { const n = u(); for (let i = 0; i < n; i++) { const idx = u(); names.set(idx, str()); } } pos = se; } } }
  pos = end;
}
const cstr = (addr) => { for (const [off, p, sz] of data) if (addr >= off && addr < off + sz) { const st = p + (addr - off); let e = st; while (e < p + sz && buf[e] && e - st < 120) e++; if (e - st >= 4 && (st === p || buf[st - 1] === 0)) { const s = buf.toString('latin1', st, e); if (/^[\x20-\x7e\t\n]+$/.test(s)) return s; } return null; } return null; };
const fname = (i) => names.get(i) || `f${i}`;

const MEM = new Set([...Array(0x3e - 0x28 + 1).keys()].map((k) => k + 0x28));
const OPS = { 0x00: 'unreachable', 0x01: 'nop', 0x05: 'else', 0x0b: 'end', 0x0f: 'return', 0x1a: 'drop', 0x1b: 'select', 0x45: 'i32.eqz', 0x46: 'i32.eq', 0x47: 'i32.ne', 0x48: 'i32.lt_s', 0x49: 'i32.lt_u', 0x4a: 'i32.gt_s', 0x4b: 'i32.gt_u', 0x4c: 'i32.le_s', 0x4d: 'i32.le_u', 0x4e: 'i32.ge_s', 0x4f: 'i32.ge_u', 0x6a: 'i32.add', 0x6b: 'i32.sub', 0x6c: 'i32.mul', 0x71: 'i32.and', 0x72: 'i32.or', 0x74: 'i32.shl', 0x75: 'i32.shr_s', 0x76: 'i32.shr_u' };
const LD = { 0x28: 'i32.load', 0x29: 'i64.load', 0x2a: 'f32.load', 0x2b: 'f64.load', 0x2c: 'i32.load8_s', 0x2d: 'i32.load8_u', 0x2e: 'i32.load16_s', 0x2f: 'i32.load16_u', 0x36: 'i32.store', 0x37: 'i64.store', 0x3a: 'i32.store8', 0x3b: 'i32.store16' };

export function disasm(fi) {
  const [s, e] = bodies[fi - nImportFuncs]; pos = s;
  const out = []; const calls = []; let depth = 1;
  const nl = u(); for (let i = 0; i < nl; i++) { u(); pos++; }
  while (pos < e) {
    const at = pos; const op = buf[pos++]; let t;
    if (op === 0x02 || op === 0x03 || op === 0x04) { const b = buf[pos]; if (b === 0x40 || (b >= 0x6f && b <= 0x7f)) pos++; else sl(); t = ['block', 'loop', 'if'][op - 2]; out.push('  '.repeat(depth) + t); depth++; continue; }
    if (op === 0x0b || op === 0x05) { depth--; out.push('  '.repeat(depth) + (op === 0x0b ? 'end' : 'else')); if (op === 0x05) depth++; continue; }
    if (op === 0x0c || op === 0x0d) t = `${op === 0x0c ? 'br' : 'br_if'} ${u()}`;
    else if (op === 0x0e) { const n = u(); const ls = []; for (let i = 0; i <= n; i++) ls.push(u()); t = `br_table ${ls.join(' ')}`; }
    else if (op === 0x10) { const f = u(); t = `call ${fname(f)}`; calls.push(f); }
    else if (op === 0x11) { t = `call_indirect type${u()} t${u()}`; }
    else if (op === 0x1c) { const n = u(); pos += n; t = 'select_t'; }
    else if (op >= 0x20 && op <= 0x24) t = `${['local.get', 'local.set', 'local.tee', 'global.get', 'global.set'][op - 0x20]} ${u()}`;
    else if (op === 0x25 || op === 0x26) t = `table.${op === 0x25 ? 'get' : 'set'} ${u()}`;
    else if (MEM.has(op)) { u(); t = `${LD[op] || 'mem' + op.toString(16)} off=${u()}`; }
    else if (op === 0x3f || op === 0x40) { pos++; t = op === 0x3f ? 'memory.size' : 'memory.grow'; }
    else if (op === 0x41) { const v = sl(); const c = v > 1024 ? cstr(v) : null; t = `i32.const ${v}` + (c ? `  ; "${c}"` : ''); }
    else if (op === 0x42) t = `i64.const ${sl(64)}`;
    else if (op === 0x43) { t = `f32.const ${buf.readFloatLE(pos)}`; pos += 4; }
    else if (op === 0x44) { t = `f64.const ${buf.readDoubleLE(pos)}`; pos += 8; }
    else if (op === 0xd0) { pos++; t = 'ref.null'; }
    else if (op === 0xd2) t = `ref.func ${u()}`;
    else if (op === 0xfc) { const x = u(); if (x === 8) { u(); pos++; } else if (x === 9 || x === 13 || (x >= 15 && x <= 17)) u(); else if (x === 10) pos += 2; else if (x === 11) pos++; else if (x === 12 || x === 14) { u(); u(); } t = `fc.${x}`; }
    else if (op === 0xfd) { const x = u(); if (x <= 11 || x === 92 || x === 93) { u(); u(); } else if (x === 12 || x === 13) pos += 16; else if (x >= 21 && x <= 34) pos++; else if (x >= 84 && x <= 91) { u(); u(); pos++; } t = `simd.${x}`; }
    else t = OPS[op] || `op${op.toString(16)}`;
    out.push('  '.repeat(depth) + t);
  }
  return { text: out.join('\n'), calls };
}

let target = process.argv[3];
if (target === '--trace') {
  const tr = JSON.parse(fs.readFileSync(process.argv[4], 'utf8'))[process.argv[5]];
  const prev = new Set(Object.entries(JSON.parse(fs.readFileSync(process.argv[4], 'utf8'))).filter(([k]) => k !== process.argv[5]).flatMap(([, v]) => v.map(([f]) => f)));
  for (const [f, c] of tr) { let n = 0; try { n = disasm(f).text.split('\n').length; } catch {} const strs = (() => { try { return [...disasm(f).text.matchAll(/; "([^"]{3,60})/g)].map((m) => m[1]).slice(0, 2).join(' | '); } catch { return ''; } })(); console.log(`#${f} ${fname(f)} x${c} ${n}i${prev.has(f) ? '' : ' NEW'} ${strs}`); }
  process.exit(0);
}
if (target === '--callers') {
  // reverse static call graph + table membership, BFS up from functions matching a const
  const re = new RegExp(process.argv[4]); const callers = new Map(); const hits = [];
  for (let f = nImportFuncs; f < nImportFuncs + bodies.length; f++) { let r; try { r = disasm(f); } catch { continue; } if (re.test(r.text)) hits.push(f); for (const c of r.calls) { if (!callers.has(c)) callers.set(c, new Set()); callers.get(c).add(f); } }
  const inTable = new Map(); elems.forEach((f, i) => { if (f !== undefined) inTable.set(f, i); });
  const seen = new Set(); let q = hits.map((f) => [f, 0]);
  while (q.length) { const [f, d] = q.shift(); if (seen.has(f)) continue; seen.add(f); const cs = [...(callers.get(f) || [])];
    console.log('  '.repeat(d) + `#${f} ${fname(f)}` + (inTable.has(f) ? ` [table ${inTable.get(f)}]` : '') + (cs.length ? '' : ' <- (no direct callers)'));
    if (d < Number(process.argv[5] || 6)) q.push(...cs.map((c) => [c, d + 1])); }
  process.exit(0);
}
if (target === '--grep') {
  const re = new RegExp(process.argv[4]);
  for (let f = nImportFuncs; f < nImportFuncs + bodies.length; f++) { let text; try { text = disasm(f).text; } catch { continue; } const lines = text.split('\n'); lines.forEach((l, i) => { if (re.test(l)) console.log(`#${f} ${fname(f)} [${i}/${lines.length}]: ${lines.slice(Math.max(0, i - 1), i + 3).map((x) => x.trim()).join(' | ')}`); }); }
  process.exit(0);
}
if (target.startsWith('@')) target = '#' + elems[Number(target.slice(1))];
let fi = target.startsWith('#') ? Number(target.slice(1)) : [...names].find(([, n]) => n === target)?.[0];
if (fi === undefined) { console.error('not found'); process.exit(1); }
const maxDepth = Number(process.argv[4] || 0); const seen = new Set();
const walk = (f, d) => {
  if (seen.has(f) || f < nImportFuncs) return; seen.add(f);
  const { text, calls } = disasm(f);
  console.log(`\n==== #${f} ${fname(f)} (${text.split('\n').length} instrs)`); console.log(text);
  if (d < maxDepth) for (const c of calls) walk(c, d + 1);
};
walk(fi, 0);
