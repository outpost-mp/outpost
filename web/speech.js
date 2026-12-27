'use strict';
// Speech to text in the chat box (speech.go): the microphone button (dictation) and audio files attached as
// transcript documents. The browser does the audio work: it records or reads the file, turns it into 16 kHz
// mono WAV pieces of up to 30 seconds and posts them one at a time; a node with a speech model answers each.
// Nothing is stored: the audio lives in this page's memory until it has been sent.
const SPEECH_RATE = 16000, SPEECH_PIECE_S = 30, SPEECH_DICTATE_MAX_S = 300, SPEECH_FILE_MAX_BYTES = 100 * 1024 * 1024, SPEECH_FILE_MAX_S = 3600;
const SPEECH_AUDIO_EXT = /\.(mp3|wav|m4a|aac|ogg|oga|opus|flac|webm)$/i;
function speechIsAudio(f) { return (f.type || '').startsWith('audio/') || SPEECH_AUDIO_EXT.test(f.name || ''); }

// speechDecode reads any audio the browser can play into mono Float32 samples at 16 kHz.
async function speechDecode(blob) {
  const Ctx = window.OfflineAudioContext || window.webkitOfflineAudioContext;
  if (!Ctx) throw new Error('This browser cannot read audio here');
  let ab;
  try { ab = await new Ctx(1, 1, SPEECH_RATE).decodeAudioData(await blob.arrayBuffer()); } catch (e) { throw new Error('This browser could not read that audio (try WAV or MP3)'); }
  const n = ab.length, out = new Float32Array(n), ch = ab.numberOfChannels;
  for (let c = 0; c < ch; c++) { const d = ab.getChannelData(c); for (let i = 0; i < n; i++) out[i] += d[i] / ch; }
  return out;
}
// speechPieces cuts samples into pieces of at most 30 seconds, each cut at the quietest 100 ms of the last two seconds.
function speechPieces(pcm) {
  const max = SPEECH_PIECE_S * SPEECH_RATE, win = SPEECH_RATE / 10, pieces = [];
  let s = 0;
  while (s < pcm.length) {
    let e = Math.min(s + max, pcm.length);
    if (e < pcm.length) {
      let best = e, low = Infinity;
      for (let p = Math.max(s + 1, e - 2 * SPEECH_RATE); p + win <= e; p += 400) {
        let sum = 0; for (let i = p; i < p + win; i += 8) sum += pcm[i] * pcm[i];
        if (sum < low) { low = sum; best = p + win / 2; }
      }
      e = Math.floor(best);
    }
    pieces.push(pcm.subarray(s, e)); s = e;
  }
  return pieces;
}
function speechSilent(p) { let sum = 0, n = 0; for (let i = 0; i < p.length; i += 16) { sum += p[i] * p[i]; n++; } return !n || Math.sqrt(sum / n) < 0.002; }
// speechWavB64 is a piece as a 16-bit mono WAV, base64.
function speechWavB64(f32) {
  const n = f32.length, buf = new ArrayBuffer(44 + n * 2), v = new DataView(buf);
  const w = (o, s) => { for (let i = 0; i < s.length; i++) v.setUint8(o + i, s.charCodeAt(i)); };
  w(0, 'RIFF'); v.setUint32(4, 36 + n * 2, true); w(8, 'WAVEfmt '); v.setUint32(16, 16, true); v.setUint16(20, 1, true); v.setUint16(22, 1, true);
  v.setUint32(24, SPEECH_RATE, true); v.setUint32(28, SPEECH_RATE * 2, true); v.setUint16(32, 2, true); v.setUint16(34, 16, true); w(36, 'data'); v.setUint32(40, n * 2, true);
  for (let i = 0; i < n; i++) { const x = Math.max(-1, Math.min(1, f32[i])); v.setInt16(44 + i * 2, x < 0 ? x * 0x8000 : x * 0x7fff, true); }
  const b = new Uint8Array(buf); let bin = '';
  for (let i = 0; i < b.length; i += 0x8000) bin += String.fromCharCode.apply(null, b.subarray(i, i + 0x8000));
  return btoa(bin);
}
// speechTranscribe sends the pieces one after another and returns the joined text. step(i, n) reports progress;
// it returns false to stop. When a piece fails, the error has the text before it (e.texts).
async function speechTranscribe(pcm, step) {
  const pieces = speechPieces(pcm), texts = [];
  for (let i = 0; i < pieces.length; i++) {
    if (step && step(i, pieces.length) === false) return null;
    if (speechSilent(pieces[i])) continue;
    let r;
    try { r = await post('/api/speech/transcribe', { audio: speechWavB64(pieces[i]) }); } catch (e) { e.texts = texts; throw e; }
    if (r.text) texts.push(r.text);
  }
  return texts;
}

// ---- audio files as documents (called from imageAttach in tools.js) ----
// host = { docs: () => the live document list, refresh }
async function speechAttach(f, host) {
  if (!state || !state.speech_ready) { toast('To turn audio into text, add Qwen3-ASR on the Models page and keep a node online.', 6000); return; }
  if (host.docs().length >= DOC_MAX) { toast(`At most ${DOC_MAX} documents per message`, 4000); return; }
  if (f.size > SPEECH_FILE_MAX_BYTES) { toast(`${f.name} is over 100 MB`, 4000); return; }
  const d = { name: (f.name || 'audio').replace(/\.[^.]+$/, '') + ' transcript.txt', size: 0, data: '', busy: 'Reading audio…', progress: 0 };
  host.docs().push(d); host.refresh();
  const live = () => host.docs().includes(d);
  try {
    const pcm = await speechDecode(f);
    if (pcm.length / SPEECH_RATE > SPEECH_FILE_MAX_S) throw new Error(`${f.name} is longer than 60 minutes`);
    if (!live()) return;
    const texts = await speechTranscribe(pcm, (i, n) => { if (!live()) return false; d.busy = `Transcribing ${i + 1} of ${n}…`; d.progress = i / n; host.refresh(); });
    if (texts === null) return;
    const text = texts.join('\n').trim();
    if (!text) throw new Error(`No speech was found in ${f.name}`);
    if (!live()) return;
    delete d.busy; d.text = text; d.size = new Blob([text]).size; d.data = textDataURL(text);
  } catch (e) {
    const i = host.docs().indexOf(d); if (i >= 0) host.docs().splice(i, 1);
    toast(e.message, 6000);
  }
  host.refresh();
}

// ---- the microphone button ----
const speechMic = { st: 'idle', rec: null, stream: null, chunks: [], timer: null, t0: 0, left: null }; // left: the chat it was started in, once another one is open (chatLeave)
function speechMicPaint() {
  const b = $('chat-mic'), t = $('chat-mic-t');
  const recording = speechMic.st === 'rec', working = speechMic.st === 'work';
  b.classList.toggle('rec', recording); b.disabled = working;
  b.setAttribute('aria-pressed', String(recording));
  b.title = recording ? 'Stop recording (Esc)' : working ? 'Turning speech into text…' : 'Dictate: speak, and the text lands here to edit before you send';
  b.setAttribute('aria-label', recording ? 'Stop recording' : working ? 'Turning speech into text' : 'Dictate');
  const s = Math.floor((Date.now() - speechMic.t0) / 1000);
  t.textContent = recording ? `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}` : working ? 'Turning speech into text…' : '';
  t.classList.toggle('hidden', speechMic.st === 'idle');
}
function speechMicShow() {
  const ready = !!(state && state.speech_ready);
  $('chat-mic').classList.toggle('hidden', !ready && speechMic.st === 'idle');
}
function speechInsert(text) {
  const box = $('chat-text'), a = box.selectionStart ?? box.value.length, z = box.selectionEnd ?? a;
  const before = box.value.slice(0, a), after = box.value.slice(z);
  const pre = before && !/\s$/.test(before) ? ' ' : '', post_ = after && !/^\s/.test(after) ? ' ' : '';
  box.value = before + pre + text + post_ + after;
  const pos = (before + pre + text).length; box.setSelectionRange(pos, pos);
  box.dispatchEvent(new Event('input', { bubbles: true })); box.focus();
}
// The words go to the chat they were said in, also when another one was opened before they were ready.
function speechLand(text) {
  const to = speechMic.left;
  if (to === null || to === chatProject + '/' + chatWant) { speechInsert(text); return; }
  BoxKeep.add(to, text); toast('What you dictated is in the box of the chat you left.', 5000);
}
// The button that stops a recording is on the chat and project pages only.
const speechAway = () => speechMic.left !== null || !['chat', 'project'].includes(page);
function speechMicStop() { if (speechMic.rec && speechMic.rec.state !== 'inactive') speechMic.rec.stop(); }
async function speechMicToggle() {
  if (speechMic.st !== 'idle') { if (speechMic.st === 'rec') speechMicStop(); return; } // a second click while the browser asks for the microphone does nothing
  if (!window.isSecureContext || !navigator.mediaDevices || !navigator.mediaDevices.getUserMedia || !window.MediaRecorder) {
    toast('The microphone needs a secure page (https) and a browser that can record. Open Outpost by its https address and accept its certificate first.', 8000); return;
  }
  let stream;
  speechMic.left = null; speechMic.st = 'ask'; // set before the prompt so a second click cannot start a second recorder
  try { stream = await navigator.mediaDevices.getUserMedia({ audio: true }); } catch (e) {
    speechMic.st = 'idle';
    toast(e && e.name === 'NotFoundError' ? 'No microphone was found.' : 'The browser did not allow the microphone. Allow it for this page in the address bar and try again.', 7000); return;
  }
  if (speechAway()) { stream.getTracks().forEach((t) => t.stop()); speechMic.st = 'idle'; return; } // allowed only after leaving
  const type = ['audio/webm;codecs=opus', 'audio/ogg;codecs=opus', 'audio/mp4'].find((t) => MediaRecorder.isTypeSupported(t));
  let rec;
  try { rec = new MediaRecorder(stream, type ? { mimeType: type } : undefined); } catch (e) {
    stream.getTracks().forEach((t) => t.stop()); speechMic.st = 'idle'; toast('This browser could not start recording.', 5000); return;
  }
  Object.assign(speechMic, { st: 'rec', rec, stream, chunks: [], t0: Date.now() });
  rec.onerror = () => { toast('The recording stopped because of a microphone error.', 5000); speechMicStop(); };
  rec.ondataavailable = (e) => { if (e.data && e.data.size) speechMic.chunks.push(e.data); };
  rec.onstop = async () => {
    clearInterval(speechMic.timer);
    stream.getTracks().forEach((t) => t.stop()); // the browser's recording light goes off
    const blob = new Blob(speechMic.chunks, { type: rec.mimeType || 'audio/webm' });
    speechMic.chunks = []; speechMic.st = 'work'; speechMicPaint();
    try {
      const texts = blob.size ? await speechTranscribe(await speechDecode(blob)) : []; // stopped at once: nothing was recorded
      const text = (texts || []).join(' ').trim();
      if (text) speechLand(text); else toast('No speech was heard.', 3500);
    } catch (e) {
      const text = (e.texts || []).join(' ').trim();
      if (text) speechLand(text);
      toast(text ? 'Only the first part of what you said was turned into text. ' + e.message : e.message, 6000);
    }
    speechMic.st = 'idle'; speechMic.rec = null; speechMicPaint(); speechMicShow();
  };
  try { rec.start(); } catch (e) {
    stream.getTracks().forEach((t) => t.stop()); speechMic.st = 'idle'; speechMic.rec = null; toast('This browser could not start recording.', 5000); return;
  }
  speechMic.timer = setInterval(() => { if (Date.now() - speechMic.t0 >= SPEECH_DICTATE_MAX_S * 1000) speechMicStop(); else speechMicPaint(); }, 250);
  speechMicPaint();
}
$('chat-mic').onclick = speechMicToggle;
window.addEventListener('hashchange', () => setTimeout(() => { if (speechMic.st === 'rec' && speechAway()) speechMicStop(); }, 0));
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && speechMic.st === 'rec') { e.preventDefault(); speechMicStop(); } });
setInterval(speechMicShow, 2000);
speechMicShow();
