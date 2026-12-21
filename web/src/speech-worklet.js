// The audio thread's part of live dictation (speech.tsx): it takes what the
// microphone delivers at the device's rate (44.1 or 48 kHz, usually) and
// posts it as 16 kHz mono 16-bit PCM, 40 ms at a time.
//
// Plain JavaScript on purpose: the browser loads this file as it is, from
// the page's own origin (the UI's Content-Security-Policy allows scripts
// from nowhere else), so the build copies it and compiles nothing.

const RATE = 16000;
// Samples per message: 40 ms.
const FRAME = 640;
// The low-pass that comes before dropping samples is a sinc under a Hann
// window with this many zero crossings on each side, tabulated for this
// many positions between two input samples.
const ZEROS = 10;
const PHASES = 32;

class SpeechPCM extends AudioWorkletProcessor {
  constructor() {
    super();
    // Input samples per output sample.
    this.step = sampleRate / RATE;
    // The cutoff as a part of the input's bandwidth: just under half the
    // new rate, so that what is above it does not fold back into the speech.
    const cutoff = Math.min(1, 1 / this.step) * 0.92;
    this.half = Math.ceil(ZEROS / cutoff);
    // taps[p] is the filter for an output sample that lies p/PHASES after
    // an input sample; each row sums to 1.
    this.taps = [];
    for (let p = 0; p < PHASES; p++) {
      const row = new Float32Array(2 * this.half);
      let sum = 0;
      for (let j = 0; j < row.length; j++) {
        const d = j - this.half + 1 - p / PHASES;
        const x = Math.PI * cutoff * d;
        const sinc = x === 0 ? 1 : Math.sin(x) / x;
        const hann = Math.abs(d) >= this.half ? 0 : 0.5 + 0.5 * Math.cos((Math.PI * d) / this.half);
        row[j] = sinc * hann;
        sum += row[j];
      }
      for (let j = 0; j < row.length; j++) row[j] /= sum;
      this.taps.push(row);
    }
    // Input that still has output to give, and where in it the next output
    // sample lies.
    this.buf = new Float32Array(8192);
    this.len = 0;
    this.pos = this.half - 1;
    this.frame = new Int16Array(FRAME);
    this.filled = 0;
    this.stopped = false;
    this.port.onmessage = () => {
      this.stopped = true;
    };
  }

  process(inputs) {
    if (this.stopped) return false;
    const channels = inputs[0];
    if (!channels || channels.length === 0) return true;
    const n = channels[0].length;
    if (this.len + n > this.buf.length) {
      // Cannot happen at the sizes above; rather a gap than a crash.
      this.len = 0;
      this.pos = this.half - 1;
    }
    // Mono: the mean of the channels.
    for (let i = 0; i < n; i++) {
      let s = 0;
      for (let c = 0; c < channels.length; c++) s += channels[c][i];
      this.buf[this.len + i] = s / channels.length;
    }
    this.len += n;

    for (;;) {
      // The input sample at or before the output sample, and the nearest
      // tabulated position after it (which may be the next input sample).
      let base = Math.floor(this.pos);
      if (base + 1 + this.half >= this.len) break;
      let phase = Math.round((this.pos - base) * PHASES);
      if (phase === PHASES) {
        phase = 0;
        base++;
      }
      const row = this.taps[phase];
      let y = 0;
      for (let j = 0, k = base - this.half + 1; j < row.length; j++, k++) y += this.buf[k] * row[j];
      y = Math.max(-1, Math.min(1, y));
      this.frame[this.filled++] = y < 0 ? y * 0x8000 : y * 0x7fff;
      if (this.filled === FRAME) {
        this.port.postMessage(this.frame.buffer, [this.frame.buffer]);
        this.frame = new Int16Array(FRAME);
        this.filled = 0;
      }
      this.pos += this.step;
    }
    // Keep what the next output samples still reach back to.
    const drop = Math.max(0, Math.floor(this.pos) - this.half + 1);
    this.buf.copyWithin(0, drop, this.len);
    this.len -= drop;
    this.pos -= drop;
    return true;
  }
}

registerProcessor("speech-pcm", SpeechPCM);
