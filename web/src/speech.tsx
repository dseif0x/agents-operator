// Speech input for the message fields: record in the browser, have the hub
// transcribe the recording (POST /speech/transcriptions), and put the text
// into the field. Nothing here sends a message: the text lands in the field
// for the owner to read, correct and send.
import { useEffect, useRef, useState } from "preact/hooks";
import { api, ApiError, onDefaults } from "./api";
import { Icon } from "./shell/icons";

/** The longest recording in seconds; at this point it stops and is transcribed. */
export const MAX_SECONDS = 300;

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
  /** Stop and throw the recording away, or give up waiting for the text. */
  cancel: () => void;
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
 * useSpeech is the microphone of one message field. onText gets what was
 * said, once the hub has transcribed it; it is never called for a cancelled
 * recording.
 */
export function useSpeech(onText: (text: string) => void): Speech {
  const [enabled, setEnabled] = useState(false);
  useEffect(() => onDefaults((d) => setEnabled(d.speech === true)), []);
  const [state, setState] = useState<Speech["state"]>("idle");
  const [seconds, setSeconds] = useState(0);
  const [error, setError] = useState("");
  const onTextRef = useRef(onText);
  onTextRef.current = onText;
  // What is going on: asking for the microphone, the recorder with its
  // stream and timer, or the upload. A new object per try, so a late answer
  // to an old one changes nothing.
  const run = useRef<{ recorder?: MediaRecorder; stream?: MediaStream; timer?: number; upload?: AbortController; discard?: boolean } | null>(null);

  const release = (r: NonNullable<typeof run.current>) => {
    if (r.timer !== undefined) clearInterval(r.timer);
    // Ends the browser's recording indicator.
    r.stream?.getTracks().forEach((t) => t.stop());
  };

  const transcribe = async (r: NonNullable<typeof run.current>, audio: Blob) => {
    setState("transcribing");
    r.upload = new AbortController();
    try {
      const text = await api.transcribe(audio, r.upload.signal);
      if (run.current !== r) return;
      if (text) onTextRef.current(text);
      else setError("No speech was recognised.");
    } catch (e) {
      if (run.current !== r) return; // cancelled
      setError(hubError(e));
    }
    run.current = null;
    setState("idle");
  };

  const start = async () => {
    const r: NonNullable<typeof run.current> = {};
    run.current = r;
    setError("");
    setSeconds(0);
    try {
      r.stream = await navigator.mediaDevices.getUserMedia({ audio: true });
    } catch (e) {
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
  };

  const cancel = () => {
    const r = run.current;
    if (!r) return;
    run.current = null;
    r.discard = true;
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

  return { available: enabled && canRecord(), state, seconds, error, toggle, cancel };
}

/**
 * insertText puts text into a field's value at the cursor, or over the
 * selection, with a space where it would otherwise touch a word. Without
 * the field (or a cursor in it) the text goes to the end.
 */
export function insertText(el: HTMLTextAreaElement | null, value: string, text: string): { value: string; caret: number } {
  const start = Math.min(el?.selectionStart ?? value.length, value.length);
  const end = Math.max(start, Math.min(el?.selectionEnd ?? start, value.length));
  const before = value.slice(0, start);
  const after = value.slice(end);
  const head = before + (before && !/\s$/.test(before) ? " " : "") + text;
  return { value: head + (after && !/^\s/.test(after) ? " " : "") + after, caret: head.length };
}

/** placeCaret puts the cursor of a field at pos once its new value is rendered; it takes the focus only where that does not open a keyboard. */
export function placeCaret(el: () => HTMLTextAreaElement | null, pos: number) {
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
