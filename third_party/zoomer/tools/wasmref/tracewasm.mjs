import fs from "node:fs";
// With an instrumented wasm (wasminstr.mjs, hook Set_Share_Mode) every function
// entry calls Set_Share_Mode(funcIndex). traceWasm counts those into row `row`
// of a shared table and keeps the last RING entries per row, so even a thread
// that never returns to its event loop can be inspected from another thread.
export const RING = 256;
export function traceLayout(funcs, rows) {
  const countsBytes = funcs * rows * 4;
  return { bytes: countsBytes + rows * (RING + 1) * 4, counts: (sab, row) => new Int32Array(sab, row * funcs * 4, funcs), ring: (sab, row) => new Int32Array(sab, countsBytes + row * (RING + 1) * 4, RING + 1) };
}
export function traceWasm(sab, row, funcs, rows = 16) {
  const L = traceLayout(funcs, rows); const counts = L.counts(sab, row); const ring = L.ring(sab, row);
  const wrap = (imports) => {
    for (const ns of Object.values(imports || {})) if (ns && typeof ns.Set_Share_Mode === 'function') {
      const orig = ns.Set_Share_Mode;
      ns.Set_Share_Mode = (i) => { if (i < funcs) { counts[i]++; const p = ring[RING]; ring[p % RING] = i; ring[RING] = p + 1; } else orig(i); };
    }
    return imports;
  };
  const W = Object.create(WebAssembly);
  W.Instance = function (mod, imports) { return new WebAssembly.Instance(mod, wrap(imports)); };
  W.instantiate = (src, imports) => WebAssembly.instantiate(src, wrap(imports));
  W.instantiateStreaming = (src, imports) => WebAssembly.instantiateStreaming(src, wrap(imports));
  return W;
}

// With a bininstr.mjs-instrumented wasm: appends every hook event (int32 LE)
// to `${file}.${thread}`, flushing synchronously every 256 events, since a
// pthread blocked in wasm never returns to its event loop.
export function binTraceWasm(file, thread) {
  const fd = fs.openSync(`${file}.${thread}`, 'w'); const b = new Int32Array(+(process.env.BINBUF || 256)); let n = 0;
  const flush = () => { if (n) fs.writeSync(fd, new Uint8Array(b.buffer, 0, n * 4)); n = 0; };
  const wrap = (imports) => {
    for (const ns of Object.values(imports || {})) if (ns && typeof ns.Set_Share_Mode === 'function') {
      const orig = ns.Set_Share_Mode;
      // BINKEEP=f,g,...: keep only entries of these functions, and decisions
      // made while the last function entered (of all) is in BINDECIN.
      const keep = process.env.BINKEEP && new Set(process.env.BINKEEP.split(',').map(Number));
      const decIn = process.env.BINDECIN && new Set(process.env.BINDECIN.split(',').map(Number));
      const dec = Number(process.env.BINDEC || -1);
      let last = -1, pend = 0;
      // BINWINDOW=f:a:b: record only while function f has been entered a..b-1 times
      const win = process.env.BINWINDOW && process.env.BINWINDOW.split(':').map(Number);
      let wn = 0;
      ns.Set_Share_Mode = (i) => {
        if (i >= 0 && i <= 1) return orig(i);
        if (win) { if (i === win[0]) wn++; if (wn < win[1] || wn >= win[2]) return; }
        if (keep) {
          if (i >= 0) { if (i !== dec) last = i; if (!keep.has(i)) return; }
          else if (!decIn || !decIn.has(last)) return;
          else if (!(~i & 1)) { pend = i; return; } // context: write it with its result
          else { b[n++] = pend; if (n === b.length) flush(); }
        }
        b[n++] = i; if (n === b.length) flush();
      };
    }
    return imports;
  };
  const W = Object.create(WebAssembly);
  W.Instance = function (mod, imports) { return new WebAssembly.Instance(mod, wrap(imports)); };
  W.instantiate = (src, imports) => WebAssembly.instantiate(src, wrap(imports));
  W.instantiateStreaming = (src, imports) => WebAssembly.instantiateStreaming(src, wrap(imports));
  W.__flush = flush;
  return W;
}
