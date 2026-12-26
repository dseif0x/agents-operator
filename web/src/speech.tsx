// Speech input for the message fields, in one of two ways:
//
//  - A recording: record in the browser, have the hub transcribe the
//    recording (POST /speech/transcriptions), and put the text into the
//    field.
//  - Live dictation, where the hub has a streaming service
//    (defaults.speech_stream): send the audio while it is spoken (WebSocket
//    /speech/stream) and write the words into the field as the service
//    recognises them; each new version of them replaces the last, and the
//    final one stays. When the stream cannot be set up (no AudioWorklet, the
//    socket does not open) the button records instead, without a word.
//
// Nothing here sends a message: the text lands in the field for the owner
// to read, correct and send.
import { useEffect, useRef, useState } from "preact/hooks";
import { api, ApiError, onDefaults, speechStreamUrl } from "./api";
import { Icon } from "./shell/icons";
import { insertText, liveCancel, liveCaret, liveFollow, liveShow, liveStart, liveValue, type LiveText } from "./speech-text";
// The audio thread's module, as a file of its own that the browser loads
// from this origin (never inlined: the Content-Security-Policy has no data:).
import workletUrl from "./speech-worklet.js?url&no-inline";

/** The longest recording in seconds; at this point it stops and is transcribed. */
export const MAX_SECONDS = 300;
/** How long a live dictation may take to set up before the button records instead. */
const CONNECT_MS = 4000;
/** How long the final text may take after the dictation was stopped; after that the words stay as they stand. */
const FINAL_MS = 15000;

// What to record in, best first. Chrome and Firefox offer WebM or Ogg with
// Opus, Safari MP4 with AAC; whatever the recorder then really uses is what
// the hub is told.
const TYPES = ["audio/webm;codecs=opus", "audio/webm", "audio/mp4", "audio/ogg;codecs=opus"];

/**
 * Whether this browser can record: it needs MediaRecorder and the microphone
 * API, and browsers only have the latter in a secure context (https, or
 * localhost).
 */
export function canRecord(): boolean {
  return typeof MediaRecorder !== "undefined" && typeof navigator.mediaDevices?.getUserMedia === "function";
}

/**
 * Whether this browser can dictate live: it needs an AudioWorklet to get at
 * the samples. Without one the button records.
 */
function canStream(): boolean {
  return typeof AudioContext !== "undefined" && typeof AudioWorkletNode !== "undefined" && typeof WebSocket !== "undefined";
}

/** The message field a microphone writes into. */
export interface SpeechField {
  /** The field itself, for its cursor; null while it is not on the page. */
  el: () => HTMLTextAreaElement | null;
  /** Its value, as the component holds it. */
  value: string;
  /** Gives it a new value. */
  set: (value: string) => void;
}

export interface Speech {
  /** The hub transcribes and the browser records; without both there is no button. */
  available: boolean;
  state: "idle" | "recording" | "transcribing";
  /** Seconds recorded so far. */
  seconds: number;
  /** What went wrong last time, until the next try. */
  error: string;
  /** Start recording; while recording, stop and transcribe. */
  toggle: () => void;
  /** Stop and throw the recording away, or give up waiting for the text; a live dictation's words are taken out of the field again. */
  cancel: () => void;
}

// What is going on: asking for the microphone, the recorder with its stream
// and timer, the upload; or, live, the audio graph, the socket and where the
// words are in the field.
interface Run {
  stream?: MediaStream;
  timer?: number;
  recorder?: MediaRecorder;
  upload?: AbortController;
  discard?: boolean;
  ctx?: AudioContext;
  node?: AudioWorkletNode;
  ws?: WebSocket;
  live?: LiveText;
  /** Set once "end" is sent: the wait for the final text. */
  wait?: number;
  /** Whether the service has recognised anything yet. */
  heard?: boolean;
}

function micError(e: unknown): string {
  switch ((e as { name?: string } | null)?.name) {
    case "NotAllowedError":
    case "SecurityError":
      return "The microphone is blocked for this site; allow it in the browser's site settings.";
    case "NotFoundError":
    case "OverconstrainedError":
      return "No microphone found.";
    case "NotReadableError":
    case "AbortError":
      return "The microphone cannot be used right now; another program may have it.";
    default:
      return "Recording could not start.";
  }
}

function hubError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 413) return "The recording is too long.";
    if (e.status === 404) return "Speech input is off on this hub.";
    return `Not transcribed: ${e.message}.`;
  }
  return "Not transcribed: the hub cannot be reached.";
}

/**
 * useSpeech is the microphone of one message field: what was said goes into
 * the field at the cursor, once the hub has transcribed the recording or,
 * live, while it is said. A cancelled recording leaves the field alone.
 */
export function useSpeech(field: SpeechField): Speech {
  const [hub, setHub] = useState({ speech: false, stream: false });
  useEffect(() => onDefaults((d) => setHub({ speech: d.speech === true, stream: d.speech_stream === true })), []);
  const [state, setState] = useState<Speech["state"]>("idle");
  const [seconds, setSeconds] = useState(0);
  const [error, setError] = useState("");
  const fieldRef = useRef(field);
  fieldRef.current = field;
  // A new object per try, so a late answer to an old one changes nothing.
  const run = useRef<Run | null>(null);

  // hush turns the microphone off: the browser's recording indicator ends,
  // and so does the audio graph of a live dictation.
  const hush = (r: Run) => {
    if (r.timer !== undefined) clearInterval(r.timer);
    r.stream?.getTracks().forEach((t) => t.stop());
    r.node?.port.postMessage("stop");
    r.node?.disconnect();
    if (r.ctx && r.ctx.state !== "closed") void r.ctx.close().catch(() => {});
    r.ctx = r.node = undefined;
  };

  const hangUp = (r: Run) => {
    const ws = r.ws;
    if (!ws) return;
    r.ws = undefined;
    ws.onopen = ws.onmessage = ws.onerror = ws.onclose = null;
    ws.close();
  };

  const release = (r: Run) => {
    hush(r);
    if (r.wait !== undefined) clearTimeout(r.wait);
    hangUp(r);
  };

  // The field as it is right now: what the owner sees, cursor included.
  const fieldNow = () => {
    const el = fieldRef.current.el();
    const value = el ? el.value : fieldRef.current.value;
    const start = Math.min(el?.selectionStart ?? value.length, value.length);
    return { el, value, start, end: Math.max(start, Math.min(el?.selectionEnd ?? start, value.length)) };
  };

  // write changes the field under a live dictation: the element first, with
  // its cursor, so that a key pressed in the same moment lands where the
  // owner expects it, then the component's own value.
  const write = (l: LiveText, start: number, end: number) => {
    const el = fieldRef.current.el();
    const value = liveValue(l);
    if (el) {
      el.value = value;
      el.setSelectionRange(start, end);
      // Words at the end of a long message stay in view.
      if (start === value.length) el.scrollTop = el.scrollHeight;
    }
    fieldRef.current.set(value);
  };

  // settle ends a live dictation and leaves the field as it is.
  const settle = (r: Run, why: string) => {
    if (run.current !== r) return;
    run.current = null;
    release(r);
    setState("idle");
    if (why) setError(why);
    else if (!r.heard) setError("No speech was recognised.");
  };

  // show puts a new version of the words into the field, after catching up
  // with what the owner typed meanwhile. False: the owner changed the words
  // themselves (or sent or cleared the message), so they are the owner's
  // now and the dictation is over.
  const show = (r: Run, text: string): boolean => {
    const f = fieldNow();
    const cur = r.live && liveFollow(r.live, f.value, f.end);
    if (!cur) {
      if (r.ws?.readyState === WebSocket.OPEN) r.ws.send('{"type":"cancel"}');
      r.heard = true;
      settle(r, "");
      return false;
    }
    const next = liveShow(cur, text);
    r.live = next;
    if (text) r.heard = true;
    if (next !== cur) write(next, liveCaret(cur, f.start, next), liveCaret(cur, f.end, next));
    return true;
  };

  // finish stops a live dictation: the microphone is off at once, the
  // service is asked for the final text, and until it comes (or does not)
  // the words stay as they stand.
  const finish = (r: Run) => {
    if (r.wait !== undefined || r.ws?.readyState !== WebSocket.OPEN) return;
    hush(r);
    r.ws.send('{"type":"end"}');
    r.wait = window.setTimeout(() => settle(r, ""), FINAL_MS);
    setState("transcribing");
  };

  // listen starts a live dictation on the stream r has. False: it could not
  // be set up, and nothing of it is left but the stream.
  const listen = async (r: Run): Promise<boolean> => {
    const ctx = r.ctx;
    if (!ctx) return false;
    try {
      const ws = new WebSocket(speechStreamUrl());
      ws.binaryType = "arraybuffer";
      r.ws = ws;
      // The hub opens the socket only once it has the service on the line.
      const open = new Promise<void>((resolve, reject) => {
        ws.onopen = () => resolve();
        ws.onerror = ws.onclose = () => reject(new Error("the stream did not open"));
      });
      const running = ctx.state === "running" ? Promise.resolve() : ctx.resume();
      // All of it in a few seconds, or it is a recording: neither a socket
      // nor an audio context that hangs may leave the button doing nothing.
      await Promise.race([
        Promise.all([open, running, ctx.audioWorklet.addModule(workletUrl)]),
        new Promise((_, reject) => setTimeout(() => reject(new Error("the stream was not ready in time")), CONNECT_MS)),
      ]);
      if (run.current !== r) return false; // cancelled meanwhile, and released
      const node = new AudioWorkletNode(ctx, "speech-pcm");
      r.node = node;
      const f = fieldNow();
      r.live = liveStart(f.value, f.start, f.end);
      // The selection is the words' place now, not the owner's cursor.
      f.el?.setSelectionRange(f.end, f.end);
      node.port.onmessage = (e: MessageEvent<ArrayBuffer>) => {
        if (ws.readyState === WebSocket.OPEN) ws.send(e.data);
      };
      ws.onmessage = (e: MessageEvent) => {
        if (run.current !== r || typeof e.data !== "string") return;
        let m: { type?: unknown; text?: unknown };
        try {
          m = JSON.parse(e.data);
        } catch {
          return;
        }
        const text = typeof m.text === "string" ? m.text.trim() : "";
        if (m.type === "partial") show(r, text);
        else if (m.type === "final") {
          if (!show(r, text)) return;
          settle(r, "");
          // Back to the field, where that does not open a keyboard.
          if (!matchMedia("(pointer: coarse)").matches) fieldRef.current.el()?.focus();
        } else if (m.type === "error") settle(r, "The speech service gave up on this dictation; the words so far stay.");
      };
      ws.onerror = null;
      ws.onclose = (e: CloseEvent) => settle(r, `The dictation ended: ${e.reason || "the connection was lost"}.`);
      ctx.createMediaStreamSource(r.stream!).connect(node);
      // The node puts out silence; having it lead somewhere keeps every
      // browser asking it for audio.
      node.connect(ctx.destination);
      const began = Date.now();
      r.timer = window.setInterval(() => {
        const s = Math.floor((Date.now() - began) / 1000);
        setSeconds(s);
        if (s >= MAX_SECONDS) finish(r);
      }, 250);
      setState("recording");
      return true;
    } catch {
      if (run.current !== r) return false;
      hangUp(r);
      r.node?.disconnect();
      void ctx.close().catch(() => {});
      r.ctx = r.node = r.live = undefined;
      return false;
    }
  };

  const transcribe = async (r: Run, audio: Blob) => {
    setState("transcribing");
    r.upload = new AbortController();
    try {
      const text = await api.transcribe(audio, r.upload.signal);
      if (run.current !== r) return;
      if (text) {
        // At the cursor; sending stays with the owner.
        const f = fieldRef.current;
        const next = insertText(f.el(), f.value, text);
        f.set(next.value);
        placeCaret(f.el, next.caret);
      } else setError("No speech was recognised.");
    } catch (e) {
      if (run.current !== r) return; // cancelled
      setError(hubError(e));
    }
    run.current = null;
    setState("idle");
  };

  const start = async () => {
    const r: Run = {};
    run.current = r;
    setError("");
    setSeconds(0);
    if (hub.stream && canStream()) {
      // Made here, in the click: a browser may refuse to start an audio
      // context that is made later.
      try {
        r.ctx = new AudioContext();
      } catch {
        /* then it is a recording */
      }
    }
    try {
      r.stream = await navigator.mediaDevices.getUserMedia({ audio: true });
    } catch (e) {
      release(r);
      if (run.current === r) {
        run.current = null;
        setError(micError(e));
      }
      return;
    }
    if (run.current !== r) {
      release(r); // cancelled while the browser asked for permission
      return;
    }
    if (await listen(r)) return;
    if (run.current !== r) return; // cancelled while the stream was set up
    const chunks: Blob[] = [];
    try {
      const type = TYPES.find((t) => MediaRecorder.isTypeSupported(t));
      r.recorder = new MediaRecorder(r.stream, { ...(type ? { mimeType: type } : {}), audioBitsPerSecond: 32000 });
    } catch {
      release(r);
      run.current = null;
      setError("This browser cannot record audio.");
      return;
    }
    const recorder = r.recorder;
    recorder.ondataavailable = (e) => {
      if (e.data.size > 0) chunks.push(e.data);
    };
    recorder.onerror = () => {
      r.discard = true;
      if (run.current === r) setError("The recording failed.");
    };
    recorder.onstop = () => {
      release(r);
      if (run.current !== r) return;
      const audio = new Blob(chunks, { type: recorder.mimeType || chunks[0]?.type || "" });
      if (r.discard || audio.size === 0) {
        run.current = null;
        setState("idle");
        if (!r.discard) setError("Nothing was recorded.");
        return;
      }
      void transcribe(r, audio);
    };
    const began = Date.now();
    r.timer = window.setInterval(() => {
      const s = Math.floor((Date.now() - began) / 1000);
      setSeconds(s);
      if (s >= MAX_SECONDS && recorder.state === "recording") recorder.stop();
    }, 250);
    recorder.start();
    setState("recording");
  };

  const toggle = () => {
    const r = run.current;
    if (!r) void start();
    else if (r.recorder?.state === "recording") r.recorder.stop();
    else if (r.live) finish(r);
  };

  const cancel = () => {
    const r = run.current;
    if (!r) return;
    run.current = null;
    r.discard = true;
    if (r.live) {
      if (r.ws?.readyState === WebSocket.OPEN) r.ws.send('{"type":"cancel"}');
      // The words go out of the field again, wherever the owner's typing
      // has moved them; words the owner changed are the owner's and stay.
      const f = fieldNow();
      const cur = liveFollow(r.live, f.value, f.end);
      if (cur) {
        const gone = liveCancel(cur);
        write(gone, liveCaret(cur, f.start, gone), liveCaret(cur, f.end, gone));
      }
    }
    release(r);
    if (r.recorder && r.recorder.state !== "inactive") r.recorder.stop();
    r.upload?.abort();
    setState("idle");
  };

  // Escape cancels, wherever the focus is; so does leaving the page.
  useEffect(() => {
    if (state === "idle") return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") cancel();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [state]);
  useEffect(() => cancel, []);

  return { available: hub.speech && canRecord(), state, seconds, error, toggle, cancel };
}

/** placeCaret puts the cursor of a field at pos once its new value is rendered; it takes the focus only where that does not open a keyboard. */
function placeCaret(el: () => HTMLTextAreaElement | null, pos: number) {
  requestAnimationFrame(() => {
    const ta = el();
    if (!ta) return;
    if (!matchMedia("(pointer: coarse)").matches) ta.focus();
    ta.setSelectionRange(pos, pos);
  });
}

function clock(seconds: number): string {
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
}

/** The microphone button of a message field; nothing when speech input is not available. */
export function SpeechButton(props: { speech: Speech; class: string; size?: number }) {
  const s = props.speech;
  if (!s.available) return null;
  const label = s.state === "recording" ? "Stop recording and transcribe" : s.state === "transcribing" ? "Transcribing…" : "Dictate: record what you say and put it into the message";
  return (
    <button
      type="button"
      class={`${props.class} speech-btn${s.state === "recording" ? " speech-rec" : ""}`}
      title={label}
      aria-label={label}
      aria-pressed={s.state === "recording"}
      disabled={s.state === "transcribing"}
      onClick={s.toggle}
    >
      <Icon name={s.state === "recording" ? "stop" : "mic"} size={props.size ?? 17} />
    </button>
  );
}

/** What a recording is doing, shown with the field: the time and Cancel, then that the hub transcribes. Nothing otherwise. */
export function SpeechStatus(props: { speech: Speech }) {
  const s = props.speech;
  if (!s.available || s.state === "idle") return null;
  return (
    <div class="speech-status">
      {s.state === "recording" ? (
        <>
          <span class="speech-dot" aria-hidden="true" />
          <span role="status">Recording</span>
          <span class="speech-time" aria-hidden="true">
            {clock(s.seconds)}
          </span>
          <span class="muted">up to {clock(MAX_SECONDS)}; nothing is sent until you send it</span>
        </>
      ) : (
        <span role="status">Transcribing…</span>
      )}
      <button type="button" class="btn small" onClick={s.cancel} title="Cancel (Esc)">
        Cancel
      </button>
    </div>
  );
}
