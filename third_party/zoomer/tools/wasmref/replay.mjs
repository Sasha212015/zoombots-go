// Replays a zoomer session capture (ZOOMER_CAPTURE=... jsonl) through Zoom's
// own WASM audio engine and compares the result with our decoder.
//
//   node replay.mjs <capture.jsonl> [outDir]
//
// Pass A (decode): Zoom decrypts+decodes+mixes -> out/zoom_ref.wav (reference PCM)
// Pass B (pipe):   Zoom only decrypts and pipes RTP out -> out/zoom_pipe.jsonl
// Compare:         our decrypted payloads vs pass B, and (if they are Opus)
//                  our Opus-decoded PCM vs pass A.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadZoomAudio } from './zoomwasm.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const [capturePath, outDir = path.join(here, 'out')] = process.argv.slice(2);
if (!capturePath) { console.error('usage: node replay.mjs <capture.jsonl> [outDir]'); process.exit(2); }
const avDir = path.join(here, 'sdk', 'av');
if (!fs.existsSync(avDir)) { console.error('missing sdk/av, run ./fetch-sdk.sh first'); process.exit(2); }
fs.mkdirSync(outDir, { recursive: true });

const SAMPLE_RATE = 48000, CHANNELS = 1, TICK_MS = 10;
const hex = (s) => Uint8Array.from(Buffer.from(s, 'hex'));
const recs = fs.readFileSync(capturePath, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l));
const session = recs.find((r) => r.kind === 'session' && r.user_id);
const meetingKey = recs.find((r) => r.kind === 'meeting_key');
const participants = new Map(recs.filter((r) => r.kind === 'participant').map((r) => [r.user_id, hex(r.data)]));
const frames = recs.filter((r) => r.kind === 'ws' && r.stream === 'a').map((r) => ({ t: r.t_ms, data: hex(r.data) }));
const ours = recs.filter((r) => r.kind === 'ours_plain').map((r) => ({ t: r.t_ms, iv: r.iv, data: hex(r.data) }));
if (!session || !meetingKey) throw new Error('capture lacks session or meeting_key record');
const typeHist = {}; for (const f of frames) typeHist['0x' + f.data[0].toString(16)] = (typeHist['0x' + f.data[0].toString(16)] || 0) + 1;
console.log(`capture: ${frames.length} audio ws frames ${JSON.stringify(typeHist)}, ${participants.size} participants, ${ours.length} ours_plain`);

async function runZoom({ pipeOut }) {
  const z = await loadZoomAudio({ avDir, verbose: !!process.env.ZOOM_VERBOSE });
  const { api, withBytes } = z;
  const h = api.init(session.user_id, String(session.meeting_number), session.conf_id || '', 0, 0, true, false, true, 1, false);
  if (!h) throw new Error('_Audio_Init returned 0');
  api.multiView(h, false);
  api.setEncryption(h, 1);
  // Same 44-byte key PDU the worker builds on cmd 156: [0]=0x66 [4]=2 [8]=32 [12..44]=key
  const keyPkt = new Uint8Array(44); keyPkt[0] = 102; keyPkt[4] = 2; keyPkt[8] = 32; keyPkt.set(hex(meetingKey.data).subarray(0, 32), 12);
  const rcKey = api.feed(h, 0, keyPkt, keyPkt.length);
  for (const [uid, sn] of participants) {
    if (sn.length !== 16 && sn.length !== 32) console.warn(`participant ${uid}: nonce length ${sn.length}, Zoom expects 16/32`);
    withBytes(sn, (p) => api.addCooker(h, uid, p, sn.length));
  }
  const piped = [];
  if (pipeOut) {
    z.M.cwrap('_Enable_Pipe_OUT_RTP', 'number', ['number', 'number'])(h, 1);
    z.ctx.pump_rtp_data = (p1, l1, p2, l2) => {
      const a = p1 && l1 ? z.M.HEAPU8.slice(p1, p1 + l1) : new Uint8Array(0);
      const b = p2 && l2 ? z.M.HEAPU8.slice(p2, p2 + l2) : new Uint8Array(0);
      piped.push({ t: z.clock.perf, head: Buffer.from(a).toString('hex'), data: Buffer.from(b).toString('hex') });
    };
  }
  const pcm = []; let nonSilent = 0;
  z.hooks.frame = (f) => { pcm.push(f.pcm); if (f.pcm.some((v) => Math.abs(v) > 1e-4)) nonSilent++; };

  const t0 = frames.length ? frames[0].t : 0; let vt = 0; const rcs = {};
  const tick = () => { z.advance(TICK_MS); vt += TICK_MS; if (!pipeOut) api.mix(h, SAMPLE_RATE / 100, 0, SAMPLE_RATE, CHANNELS); };
  frames.forEach((f, i) => {
    while (vt < f.t - t0) tick();
    if (f.data[0] === 0x00 || f.data[0] === 0x01) return; // ping / skipped by Zoom's worker
    const rc = api.feed(h, 0, f.data, f.data.length); rcs[rc] = (rcs[rc] || 0) + 1;
    if (i % 3 === 0) api.nack(h);
  });
  for (let i = 0; i < 100; i++) tick(); // drain jitter buffer
  return { rcKey, rcs, pcm, nonSilent, piped };
}

function writeWav(file, chunks, rate) {
  const n = chunks.reduce((a, c) => a + c.length, 0), buf = Buffer.alloc(44 + n * 2);
  buf.write('RIFF', 0); buf.writeUInt32LE(36 + n * 2, 4); buf.write('WAVEfmt ', 8); buf.writeUInt32LE(16, 16);
  buf.writeUInt16LE(1, 20); buf.writeUInt16LE(1, 22); buf.writeUInt32LE(rate, 24); buf.writeUInt32LE(rate * 2, 28);
  buf.writeUInt16LE(2, 32); buf.writeUInt16LE(16, 34); buf.write('data', 36); buf.writeUInt32LE(n * 2, 40);
  let o = 44; for (const c of chunks) for (const v of c) { buf.writeInt16LE(Math.max(-32768, Math.min(32767, Math.round(v * 32767))), o); o += 2; }
  fs.writeFileSync(file, buf);
}
const concat = (chunks) => { const out = new Float32Array(chunks.reduce((a, c) => a + c.length, 0)); let o = 0; for (const c of chunks) { out.set(c, o); o += c.length; } return out; };

// Best-lag normalized cross-correlation + SNR of b against reference a.
function compare(a, b, maxLag = SAMPLE_RATE) {
  const step = 4; let best = { lag: 0, ncc: -Infinity };
  const n = Math.min(a.length, b.length);
  for (let lag = -maxLag; lag <= maxLag; lag += 48) {
    let ab = 0, aa = 0, bb = 0;
    for (let i = Math.max(0, -lag); i < n && i + lag < b.length; i += step) { const x = a[i], y = b[i + lag]; ab += x * y; aa += x * x; bb += y * y; }
    const ncc = ab / Math.sqrt(aa * bb || 1); if (ncc > best.ncc) best = { lag, ncc };
  }
  for (let lag = best.lag - 48; lag <= best.lag + 48; lag++) {
    let ab = 0, aa = 0, bb = 0;
    for (let i = Math.max(0, -lag); i < n && i + lag < b.length; i++) { const x = a[i], y = b[i + lag]; ab += x * y; aa += x * x; bb += y * y; }
    const ncc = ab / Math.sqrt(aa * bb || 1); if (ncc > best.ncc) best = { lag, ncc };
  }
  let sig = 0, err = 0;
  for (let i = Math.max(0, -best.lag); i < n && i + best.lag < b.length; i++) { sig += a[i] ** 2; err += (a[i] - b[i + best.lag]) ** 2; }
  return { lagSamples: best.lag, lagMs: best.lag / 48, ncc: +best.ncc.toFixed(4), snrDb: +(10 * Math.log10(sig / (err || 1e-12))).toFixed(2) };
}

const A = await runZoom({ pipeOut: false });
writeWav(path.join(outDir, 'zoom_ref.wav'), A.pcm, SAMPLE_RATE);
console.log(`pass A (Zoom decode): key rc=${A.rcKey} feed rcs=${JSON.stringify(A.rcs)} frames=${A.pcm.length} non-silent=${A.nonSilent} -> ${path.join(outDir, 'zoom_ref.wav')}`);

const B = await runZoom({ pipeOut: true });
fs.writeFileSync(path.join(outDir, 'zoom_pipe.jsonl'), B.piped.map((p) => JSON.stringify(p)).join('\n'));
console.log(`pass B (Zoom pipe-out): ${B.piped.length} packets -> ${path.join(outDir, 'zoom_pipe.jsonl')}`);

if (ours.length) {
  // Decrypt-level: does each of our plaintexts appear in what Zoom piped out?
  const pipedBlobs = B.piped.map((p) => p.head + p.data);
  let found = 0; const misses = [];
  for (const o of ours) { const h = Buffer.from(o.data).toString('hex'); if (pipedBlobs.some((b) => b.includes(h))) found++; else if (misses.length < 3) misses.push({ iv: o.iv, ours: h.slice(0, 64) }); }
  console.log(`decrypt check: ${found}/${ours.length} of our plaintexts found verbatim in Zoom's piped RTP`);
  if (misses.length) console.log('  first misses:', misses, '\n  first piped:', B.piped.slice(0, 2));

  // Decode-level: try decoding our plaintext as raw Opus and compare with Zoom PCM.
  let OpusDecoder;
  try { ({ OpusDecoder } = await import('opus-decoder')); } catch { console.log('decode check skipped: run `npm install` in tools/wasmref'); }
  if (OpusDecoder) {
    const dec = new OpusDecoder({ sampleRate: SAMPLE_RATE, channels: CHANNELS }); await dec.ready;
    // Place each decoded frame on the capture timeline (arrival time of the
    // websocket frame carrying that IV), the same clock pass A ran on, so the
    // two WAVs line up apart from Zoom's jitter-buffer delay.
    const ivTime = new Map();
    for (const f of frames) {
      if (f.data[0] !== 0x6b || f.data.length < 23) continue;
      const rtp = f.data.subarray(23, 23 + ((f.data[21] << 8) | f.data[22]));
      let off = 12 + 4 * (rtp[0] & 15);
      if (rtp[0] & 16) off += 4 + 4 * ((rtp[off + 2] << 8) | rtp[off + 3]);
      ivTime.set(Buffer.from(rtp.subarray(off + 3, off + 15)).toString('hex'), f.t);
    }
    const t0 = frames.length ? frames[0].t : 0;
    const timeline = new Float32Array(concat(A.pcm).length);
    let bad = 0, placed = 0;
    for (const o of ours) {
      let pcm;
      try { const r = dec.decodeFrame(o.data); if (r.errors?.length) bad++; pcm = r.channelData[0]; } catch { bad++; continue; }
      const t = ivTime.get(o.iv);
      if (t === undefined || !pcm) continue;
      const at = Math.round((t - t0) * SAMPLE_RATE / 1000);
      if (at >= 0 && at < timeline.length) { timeline.set(pcm.subarray(0, Math.min(pcm.length, timeline.length - at)), at); placed++; }
    }
    dec.free();
    writeWav(path.join(outDir, 'ours.wav'), [timeline], SAMPLE_RATE);
    console.log(`decode check: ${ours.length - bad}/${ours.length} of our payloads decoded as raw Opus, ${placed} placed on the capture timeline -> ${path.join(outDir, 'ours.wav')}`);
    if (placed && A.nonSilent) console.log('  ours vs zoom_ref (aligned):', compare(concat(A.pcm), timeline));
  }
} else {
  console.log('no ours_plain records in capture (was the audio example run with ZOOMER_CAPTURE?)');
}
