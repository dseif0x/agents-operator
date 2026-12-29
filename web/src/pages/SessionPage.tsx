import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { api, subscribeSessions, type Session, type SessionEvent } from "../api";
import { Link, navigate } from "../router";
import { Terminal, type TerminalHandle } from "../components/Terminal";
import { KeyBar } from "../components/KeyBar";
import { activityLabel, stateLabel, timeAgo } from "../util";
import { toggleTheme } from "../theme";
import { unwrapLines } from "../unwrap";
import { confirmDialog } from "../dialog";

export function SessionPage({ id }: { id: string }) {
  const [session, setSession] = useState<Session | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const [drawer, setDrawer] = useState<null | "events" | "logs" | "info">(null);
  const [sheet, setSheet] = useState<null | "select" | "links" | "paste">(null);
  const [notice, setNotice] = useState("");
  const [ctrl, setCtrl] = useState(false);
  const term = useRef<TerminalHandle>(null);
  const page = useRef<HTMLDivElement>(null);

  // Phones. The on-screen keyboard only shrinks the visual viewport, not a
  // position:fixed layout, so the page takes its height from the visual
  // viewport: the terminal shrinks to what is visible, the PTY is resized
  // and the TUI lays itself out for the smaller screen. A pinch-zoomed
  // viewport is left alone, and the document itself is never allowed to
  // stay scrolled: a page that Safari left panned after a keyboard went
  // away (and restored that way on reload) is one where a tap on the
  // terminal no longer brings the keyboard back.
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    // Relative to the scale the page loaded at: Safari's per-site page zoom
    // is reported in `scale` as well and is not a pinch.
    const baseScale = vv.scale;
    const zoomed = () => vv.scale > baseScale * 1.1;
    const apply = () => {
      const el = page.current;
      if (!el || zoomed()) return;
      el.style.height = `${Math.round(vv.height)}px`;
    };
    // If Safari still pans the visual viewport (a drag that started on the
    // top bar, say), snap it back instead of following it.
    const snap = () => {
      if (zoomed()) return;
      if (vv.offsetTop > 0 || window.scrollY > 0) window.scrollTo(0, 0);
    };
    window.scrollTo(0, 0);
    apply();
    vv.addEventListener("resize", apply);
    vv.addEventListener("scroll", snap);
    return () => {
      vv.removeEventListener("resize", apply);
      vv.removeEventListener("scroll", snap);
    };
  }, []);

  const flash = (msg: string) => {
    setNotice(msg);
    setTimeout(() => setNotice(""), 1800);
  };

  // The select sheet shows a snapshot taken when it opens. Rendering the
  // live screen instead replaced the text under the finger on every page
  // render while a TUI was redrawing (a spinner is enough), which cancels a
  // native selection: nothing could be selected until it went quiet. The
  // terminal is blurred too, or iOS keeps routing the long-press to its
  // focused textarea.
  const [snapshot, setSnapshot] = useState({ text: "", cols: 0 });
  const openSelect = () => {
    if (sheet === "select") return setSheet(null);
    const t = term.current;
    setSnapshot({ text: t?.selection() || t?.screenText() || "", cols: t?.cols() ?? 0 });
    (document.activeElement as HTMLElement | null)?.blur?.();
    setSheet("select");
  };

  const copy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      flash("Copied");
    } catch {
      flash("Copy failed; long-press the text instead");
    }
  };

  // Paste button. readText() is started synchronously inside the tap (no
  // await before it), which is what iOS requires. iOS still refuses it at
  // times: the next touch dismissed its "Paste" callout, or the clipboard
  // holds no plain text. Then the paste sheet opens: a text field the
  // phone's own long-press → Paste fills, which needs no permission at all.
  // The terminal is not re-focused afterwards: a focus outside the tap
  // leaves iOS with a focused field and a hidden keyboard.
  const pasteFromClipboard = () => {
    let read: Promise<string>;
    try {
      read = navigator.clipboard.readText();
    } catch {
      read = Promise.reject(new Error("no clipboard API"));
    }
    read.then(
      (text) => {
        if (text) term.current?.paste(text);
        else flash("Clipboard is empty");
      },
      () => setSheet("paste"),
    );
  };

  const load = () =>
    api
      .session(id)
      .then((s) => {
        setSession(s);
        setError("");
      })
      .catch((e) => setError((e as Error).message));

  useEffect(() => {
    load();
    const stop = subscribeSessions((type, sid, s) => {
      if (sid !== id) return;
      if (type === "deleted") navigate("/", true);
      else if (s) setSession(s);
    }, load);
    return stop;
  }, [id]);

  const act = async (what: string, fn: () => Promise<unknown>) => {
    setBusy(what);
    setError("");
    try {
      await fn();
      await load();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy("");
    }
  };

  const del = async () => {
    if (!session) return;
    if (!(await confirmDialog({ title: `Delete ${session.name}?`, message: "Its volume is deleted too. This cannot be undone.", confirmLabel: "Delete session", danger: true }))) return;
    act("delete", () => api.deleteSession(id).then(() => navigate("/", true)));
  };

  const s = session;
  const canAttach = s?.state === "running";

  return (
    <div class="term-page" ref={page}>
      <div class="topbar">
        <Link href="/" class="btn small" title="Back to sessions">
          ←
        </Link>
        <span class={`dot ${s?.state ?? ""}`} />
        <span class="name">{s?.name ?? "…"}</span>
        {s && <span class="badge agent">{s.agent}</span>}
        {s && s.state !== "running" && <span class="badge">{stateLabel(s.state)}</span>}
        {s?.needs_attention && <span class="badge attention">needs you</span>}
        {s?.activity && s.state === "running" && (
          <span class={`badge act ${s.activity.state}`} title={s.activity.message || ""}>
            {activityLabel(s.activity)}
          </span>
        )}
        {s?.agent_running === false && s.state === "running" && (
          <span class="badge">exited {s.exit_code !== undefined ? s.exit_code : ""}</span>
        )}
        <span class="grow" />
        {s && (s.state === "stopped" || s.state === "failed") && (
          <>
            <button class="btn small primary" disabled={!!busy} onClick={() => act("start", () => api.startSession(id))}>
              Start
            </button>
            <Link href={`/sessions/${id}/edit`} class="btn small" title="Change the settings the next start uses">
              Edit
            </Link>
          </>
        )}
        {s && (s.state === "running" || s.state === "creating") && (
          <button class="btn small" disabled={!!busy} onClick={() => act("restart", () => api.restartSession(id))}>
            Restart
          </button>
        )}
        <button class="btn small" onClick={() => setDrawer(drawer ? null : "events")} title="Events and logs">
          ☰
        </button>
        <button class="btn small" onClick={toggleTheme} title="Toggle theme">
          ◐
        </button>
        <button class="btn small danger" disabled={!!busy} onClick={del}>
          Delete
        </button>
      </div>

      <div class="term-wrap">
        {error && <div class="banner error">{error}</div>}
        {canAttach ? (
          <Terminal ref={term} sessionId={id} onCtrlChange={setCtrl} />
        ) : (
          <div class="overlay">
            {s ? (
              <>
                <div style="font-size:18px">{stateLabel(s.state)}</div>
                {s.state_reason && <div class="mono" style="font-size:13px">{s.state_reason}</div>}
                {(s.state === "creating" || s.state === "stopping" || s.state === "restarting" || s.state === "deleting") && <div>working…</div>}
                {(s.state === "stopped" || s.state === "failed") && (
                  <div>
                    The volume is kept. Press <b>Start</b> to recreate the pod.
                    {s.state === "failed" && (
                      <>
                        {" "}
                        <button class="btn small" onClick={() => setDrawer("logs")}>
                          view pod logs
                        </button>
                      </>
                    )}
                  </div>
                )}
              </>
            ) : (
              <div>{error || "Loading…"}</div>
            )}
          </div>
        )}
        {drawer && s && <Drawer session={s} tab={drawer} setTab={setDrawer} onClose={() => setDrawer(null)} />}
        {sheet === "select" && (
          <TextSheet title="Screen text" text={snapshot.text} cols={snapshot.cols} onCopy={copy} onClose={() => setSheet(null)} />
        )}
        {sheet === "links" && <LinksSheet links={term.current?.links() ?? []} onCopy={copy} onClose={() => setSheet(null)} />}
        {sheet === "paste" && (
          <PasteSheet
            onSend={(text) => {
              term.current?.paste(text);
              setSheet(null);
            }}
            onClose={() => setSheet(null)}
          />
        )}
        {notice && <div class="toast">{notice}</div>}
      </div>

      {canAttach && (
        <KeyBar
          onKey={(seq) => term.current?.sendKey(seq)}
          ctrl={ctrl}
          onCtrl={() => term.current?.toggleCtrl()}
          onPaste={pasteFromClipboard}
          onSelect={openSelect}
          onLinks={() => setSheet(sheet === "links" ? null : "links")}
        />
      )}
    </div>
  );
}

// PasteSheet: the fallback when the clipboard can't be read directly. The
// field takes the phone's own long-press → Paste (no permission prompt);
// Send hands the text to the session as a paste.
function PasteSheet(props: { onSend: (text: string) => void; onClose: () => void }) {
  const [text, setText] = useState("");
  return (
    <div class="sheet">
      <header>
        <b>Paste</b>
        <span style="flex:1" />
        <button class="btn small primary" disabled={!text} onClick={() => props.onSend(text)}>
          Send
        </button>
        <button class="btn small" onClick={props.onClose}>
          ✕
        </button>
      </header>
      <p class="hint" style="margin:8px 12px">
        The clipboard couldn't be read directly. Long-press the field below and choose Paste, then Send.
      </p>
      <textarea
        class="paste-field"
        value={text}
        onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
        autocomplete="off"
        autocapitalize="off"
        spellcheck={false}
        placeholder="Long-press here → Paste"
      />
    </div>
  );
}

// TextSheet shows terminal text in a natively selectable box, because xterm
// swallows touch selection gestures on phones. Rows a TUI wrapped itself are
// joined back (unwrapLines) unless "Raw rows" is picked; the choice is kept.
function TextSheet(props: { title: string; text: string; cols: number; onCopy: (t: string) => void; onClose: () => void }) {
  const [raw, setRaw] = useState(() => {
    try {
      return localStorage.getItem(rawKey) === "1";
    } catch {
      return false;
    }
  });
  const toggle = () => {
    setRaw(!raw);
    try {
      localStorage.setItem(rawKey, raw ? "0" : "1");
    } catch {
      // per-device convenience only
    }
  };
  const text = useMemo(() => (raw ? props.text : unwrapLines(props.text, props.cols)), [raw, props.text, props.cols]);
  return (
    <div class="sheet">
      <header>
        <b>{props.title}</b>
        <span style="flex:1" />
        <button class="btn small" onClick={toggle} title="Join the rows a program wrapped itself, or show them as on screen">
          {raw ? "Join rows" : "Raw rows"}
        </button>
        <button class="btn small" onClick={() => props.onCopy(text)}>
          Copy all
        </button>
        <button class="btn small" onClick={props.onClose}>
          ✕
        </button>
      </header>
      <pre class="selectable">{text || "(nothing on screen)"}</pre>
    </div>
  );
}

const rawKey = "agents-operator.selectRaw";

function LinksSheet(props: { links: string[]; onCopy: (t: string) => void; onClose: () => void }) {
  return (
    <div class="sheet">
      <header>
        <b>Links on screen</b>
        <span style="flex:1" />
        <button class="btn small" onClick={props.onClose}>
          ✕
        </button>
      </header>
      <div class="body">
        {props.links.length === 0 && <div class="muted">No links on screen.</div>}
        {props.links.map((l) => (
          <div class="link-row">
            <a href={l} target="_blank" rel="noopener noreferrer" class="mono">
              {l}
            </a>
            <button class="btn small" onClick={() => props.onCopy(l)}>
              Copy
            </button>
          </div>
        ))}
      </div>
    </div>
  );
}

function Drawer(props: { session: Session; tab: "events" | "logs" | "info"; setTab: (t: "events" | "logs" | "info") => void; onClose: () => void }) {
  const [events, setEvents] = useState<SessionEvent[]>([]);
  const [logs, setLogs] = useState("");
  const [err, setErr] = useState("");
  const s = props.session;

  useEffect(() => {
    setErr("");
    if (props.tab === "events") api.sessionEvents(s.id).then((r) => setEvents(r.events)).catch((e) => setErr((e as Error).message));
    if (props.tab === "logs") api.sessionLogs(s.id).then(setLogs).catch((e) => setErr((e as Error).message));
  }, [props.tab, s.id, s.state]);

  return (
    <div class="drawer">
      <header>
        <div class="tabs">
          {(["events", "logs", "info"] as const).map((t) => (
            <button class={`btn small ${props.tab === t ? "primary" : ""}`} onClick={() => props.setTab(t)}>
              {t}
            </button>
          ))}
        </div>
        <span class="grow" style="flex:1" />
        <button class="btn small" onClick={props.onClose}>
          ✕
        </button>
      </header>
      <div class="body">
        {err && <div class="error">{err}</div>}
        {props.tab === "events" && (
          <div class="events">
            <ul>
              {events.map((e) => (
                <li>
                  <span class="when">
                    {timeAgo(e.at)} · {e.kind}
                  </span>
                  <div>{e.message}</div>
                </li>
              ))}
              {events.length === 0 && <li class="muted">no events</li>}
            </ul>
          </div>
        )}
        {props.tab === "logs" && <pre>{logs || "(no output)"}</pre>}
        {props.tab === "info" && (
          <pre>
            {[
              `id:            ${s.id}`,
              `pod:           ${s.pod_name}`,
              `state:         ${s.state}${s.state_reason ? " (" + s.state_reason + ")" : ""}`,
              `agent:         ${s.agent}${s.autonomous ? " (autonomous)" : ""}${s.git_credentials === false ? " (no git credentials)" : ""}${s.pick_git_accounts ? ` (git accounts picked: ${s.git_accounts?.length ?? 0})` : ""}${s.context_compression ? " (billion-context)" : ""}${s.notifications === false ? " (no notifications)" : ""}`,
              ...(s.repos?.length
                ? s.repos.map((r, i) => `${i === 0 ? "repos:         " : "               "}/workspace/${r.path}  ←  ${r.url}${r.branch ? " @ " + r.branch : ""}`)
                : ["repos:         (none)"]),
              `starts in:     /workspace${s.work_dir ? "/" + s.work_dir : ""}`,
              ...(s.offline ? ["network:       offline (no internet, no DNS)"] : []),
              ...(s.egress?.length ? [`local network: ${s.egress.join(", ")}`] : []),
              ...(s.agent_definition ? [`agent def:     ${(s.agent_definition.match(/^name:\s*(\S+)/m) || [])[1] || "(set)"}`] : []),
              `handle:        @${s.handle}`,
              ...(s.persona ? [`persona:       ${s.persona.length} chars`] : []),
              `image tag:     ${s.image_tag || "(default)"}`,
              `pvc:           ${s.pvc_size} ${s.storage_class}`,
              ...(s.resources?.requests?.memory ? [`reserved:      memory ${s.resources.requests.memory}`] : []),
              `limits:        cpu ${s.resources?.limits?.cpu || "default"}, memory ${s.resources?.limits?.memory || "default"}${Object.entries(
                s.resources?.limits || {},
              )
                .filter(([k, v]) => k !== "cpu" && k !== "memory" && v)
                .map(([k, v]) => `, ${k} ${v}`)
                .join("")}`,
              `runtime class: ${s.runtime_class || "(chart default)"}`,
              `k8s access:    ${s.k8s_access === "namespace" ? "read-only + write in " + (s.k8s_namespaces || []).join(", ") : s.k8s_access === "namespace-only" ? "only " + (s.k8s_namespaces || []).join(", ") + " (read and write)" : s.k8s_access === "readonly" ? "read-only ServiceAccount mounted" : s.k8s_access === "sandbox" ? sandboxSummary(s) : "none"}`,
              Object.keys(s.node_selector || {}).length
                ? `node selector: ${Object.entries(s.node_selector)
                    .map(([k, v]) => `${k}=${v}`)
                    .join(", ")}`
                : "",
              s.tolerations?.length
                ? `tolerations:   ${s.tolerations
                    .map((t) => `${t.key || "*"}${t.operator === "Equal" ? "=" + (t.value ?? "") : ""}${t.effect ? ":" + t.effect : ""}${t.tolerationSeconds !== undefined ? "/" + t.tolerationSeconds : ""}`)
                    .join(", ")}`
                : "",
              `created:       ${s.created_at}`,
              `last attached: ${s.last_attached_at || "never"}`,
              `last output:   ${s.last_output_at || "never"}`,
              `clients:       ${s.clients}`,
              s.runner_error ? `runner error:  ${s.runner_error}` : "",
              Object.keys(s.env || {}).length ? `env:           ${Object.keys(s.env).join(", ")}` : "",
            ]
              .filter(Boolean)
              .join("\n")}
          </pre>
        )}
      </div>
    </div>
  );
}

/** One line about a sandbox session's cluster for the details panel. */
function sandboxSummary(s: Session): string {
  if (!s.sandbox_namespace) return "sandbox cluster (not enabled on this hub)";
  return `sandbox cluster in ${s.sandbox_namespace}` + (s.sandbox_host ? `, ingress *.${s.sandbox_host}` : "");
}

