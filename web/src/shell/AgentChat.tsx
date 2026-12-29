// An agent's own conversation: your messages, its answers, its work steps
// folded per turn, the queue, and the composer.
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import { createPortal } from "preact/compat";
import { api, MAX_FILE_BYTES, subscribeChats, subscribeItems, type Chat, type ConvItem, type Session, type SubSteps } from "../api";
import { newestPage, putItem, putSub } from "../items";
import { newProjectPrompt, projectLabel, useProjects } from "../projects";
import { Link, navigate } from "../router";
import { copyCode, renderMessage } from "../markdown";
import { previewKind, TextPreview, VideoFile } from "../attachments";
import { Avatar } from "./Avatar";
import { Icon } from "./icons";
import { agentLabel, agentStatus, longTime, shortTime } from "./format";
import { RoutineList, triggerIcon } from "./Routines";
import { loadDraft, saveDraft } from "../drafts";
import { followMediaLoads } from "../followMedia";
import { insertText, placeCaret, SpeechButton, SpeechStatus, useSpeech } from "../speech";
import { confirmDialog, errorDialog, promptCheckDialog } from "../dialog";

type Block =
  | { type: "user"; item: ConvItem }
  | { type: "text"; item: ConvItem }
  | { type: "files"; item: ConvItem }
  | { type: "steps"; items: ConvItem[]; key: string }
  | { type: "error"; item: ConvItem }
  | { type: "notice"; item: ConvItem }
  | { type: "date"; key: string; at: string }
  | { type: "routine"; item: ConvItem; folded: ConvItem[] }
  | { type: "request"; item: ConvItem }
  | { type: "tasks"; item: ConvItem; key: string };

// Messages per page; the steps between them come along without counting.
const PAGE = 60;

function draftKey(id: string) {
  return `agents-operator.draft.${id}`;
}

export function AgentChat({ session }: { session: Session }) {
  const id = session.id;
  const [items, setItems] = useState<ConvItem[] | null>(null);
  const [hasMore, setHasMore] = useState(false);
  const [error, setError] = useState("");
  const [panel, setPanel] = useState(false);
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const stick = useRef(true);

  const [loadingOlder, setLoadingOlder] = useState(false);

  useEffect(() => {
    setSlot(document.getElementById("sh-topbar-slot"));
    let live = true;
    // What changes while a page is on its way, applied on top of it: the
    // page may have been read before the change.
    let loading = 0;
    let missed: ((cur: ConvItem[]) => ConvItem[])[] = [];
    const change = (fn: (cur: ConvItem[]) => ConvItem[]) => {
      if (loading) missed.push(fn);
      setItems((cur) => cur && fn(cur));
    };
    const load = () => {
      loading++;
      api
        .chatItems(id, 0, PAGE)
        .then((r) => {
          if (!live) return;
          const fns = missed;
          setItems((cur) => {
            const next = newestPage(cur, r.items);
            if (!next.kept) setHasMore(r.has_more);
            return fns.reduce((list, fn) => fn(list), next.items);
          });
          setError("");
        })
        .catch((e) => live && setError((e as Error).message))
        .finally(() => {
          if (--loading === 0) missed = [];
        });
    };
    // The event stream loads the page once it is open (at once if it is), so
    // nothing falls between the two. Without a stream the chat still shows.
    let asked = false;
    const stop = subscribeItems(
      id,
      (it) => change((cur) => putItem(cur, it)),
      () => {
        asked = true;
        load();
      },
      (key, sub) => change((cur) => putSub(cur, key, sub)),
    );
    const fallback = setTimeout(() => asked || load(), 1500);
    return () => {
      live = false;
      clearTimeout(fallback);
      stop();
    };
  }, [id]);

  const loadOlder = async () => {
    if (!items?.length || loadingOlder) return;
    const el = scroller.current;
    setLoadingOlder(true);
    try {
      const r = await api.chatItems(id, items[0].id, PAGE);
      const before = el ? el.scrollHeight - el.scrollTop : 0;
      setHasMore(r.has_more);
      setItems((cur) => {
        const first = cur?.[0]?.id ?? Infinity;
        return [...r.items.filter((x) => x.id < first), ...(cur ?? [])];
      });
      setError("");
      requestAnimationFrame(() => {
        if (el) el.scrollTop = el.scrollHeight - before;
      });
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoadingOlder(false);
    }
  };

  // Follow the end of the conversation while the reader is there.
  useLayoutEffect(() => {
    const el = scroller.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [items, session.conversation?.turn]);
  // Pictures loading above must not push the end out of view.
  useEffect(() => {
    const el = scroller.current;
    return el ? followMediaLoads(el, () => stick.current) : undefined;
  }, [id]);
  const onScroll = () => {
    const el = scroller.current;
    if (el) stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
  };

  const queued = (items ?? []).filter((it) => it.kind === "user" && it.status === "queued");
  const blocks = useMemo(() => toBlocks((items ?? []).filter((it) => !(it.kind === "user" && it.status === "queued"))), [items]);
  const conv = session.conversation ?? {};
  const working = Boolean(conv.turn) && session.state === "running";
  // A command runs in the foreground that Claude Code can move to the
  // background (its Ctrl+B).
  const foreground =
    working && session.agent === "claude" && (items ?? []).some((it) => it.kind === "tool" && it.status === "running" && it.data.tool?.kind === "command" && !it.data.parent);
  const status = agentStatus(session);

  const header = (
    <>
      <span class="sh-title">
        <Avatar id={id} size={22} status={status} />
        <span>{session.name}</span>
      </span>
      {(conv.background?.length ?? 0) > 0 && <BackgroundChip items={conv.background!} />}
      {conv.model && <ModelPicker session={session} />}
      <ContextRing used={conv.context} size={conv.context_window} />
      <SessionMenu session={session} />
      <button class="sh-icon-btn" title="Details" onClick={() => setPanel((p) => !p)}>
        <Icon name="panel" size={18} />
      </button>
    </>
  );

  return (
    <div style={{ display: "flex", flex: 1, minHeight: 0 }}>
      {slot && createPortal(header, slot)}
      <div style={{ display: "flex", flexDirection: "column", flex: 1, minWidth: 0, position: "relative" }}>
        <div class="cv-banners">
          {session.state !== "running" && <StateBanner session={session} />}
          {session.state === "running" && conv.error && (
            <div class="cv-banner bad">
              <Icon name="alert" size={18} />
              <span class="text">
                {conv.error}
                <br />
                <span style={{ color: "var(--sh-muted)" }}>If the CLI needs a login, run it in the terminal (for example `claude /login`).</span>
              </span>
              <Link href={`/sessions/${id}/terminal`} class="sh-btn small">
                <Icon name="terminal" size={15} /> Terminal
              </Link>
            </div>
          )}
        </div>
        <div
          class="cv-scroll"
          ref={scroller}
          onScroll={onScroll}
          onClick={(e) => {
            const copy = (e.target as HTMLElement).closest<HTMLElement>(".code-copy");
            if (copy) {
              e.preventDefault();
              copyCode(copy);
            }
          }}
        >
          <div class="cv-inner">
            {error && <div class="cv-error">{error}</div>}
            {items === null && !error && <div class="cv-notice">Loading…</div>}
            {hasMore && (
              <button class="sh-btn small cv-load-more" onClick={loadOlder} disabled={loadingOlder}>
                {loadingOlder ? "Loading…" : "Load earlier messages"}
              </button>
            )}
            {items?.length === 0 && (
              <div class="sh-placeholder" style={{ marginTop: "12vh" }}>
                <Avatar id={id} size={64} status={status} />
                <h2>{session.name}</h2>
                {session.persona ? session.persona.split("\n")[0] : `${agentLabel[session.agent] ?? session.agent} in its own workspace.`}
                <div style={{ marginTop: 6, fontSize: 12.5 }}>@{session.handle}</div>
              </div>
            )}
            {blocks.map((b) => (
              <BlockView key={b.type === "steps" || b.type === "date" || b.type === "tasks" ? b.key : b.item.key} b={b} session={session} />
            ))}
            {working && <Working session={session} />}
          </div>
        </div>
        <Bottom session={session} queued={queued} working={working} foreground={foreground} onSent={() => (stick.current = true)} />
      </div>
      {panel && <InfoPanel session={session} onClose={() => setPanel(false)} />}
    </div>
  );
}

/** Groups items into what the timeline shows. */
function toBlocks(items: ConvItem[]): Block[] {
  const out: Block[] = [];
  let steps: ConvItem[] | null = null;
  let lastDay = "";
  let lastAt = 0;
  let quietTurn: { turn: string; block: Block } | null = null;
  for (const it of items) {
    const at = new Date(it.created_at);
    const day = at.toDateString();
    if (day !== lastDay || at.getTime() - lastAt > 3 * 3600_000) {
      out.push({ type: "date", key: `date-${it.id}`, at: it.created_at });
      lastDay = day;
      steps = null;
    }
    lastAt = at.getTime();
    if (quietTurn && it.turn && it.turn === quietTurn.turn && it.kind !== "user") {
      (quietTurn.block as { folded: ConvItem[] }).folded.push(it);
      continue;
    }
    if (it.kind === "request") {
      steps = null;
      out.push({ type: "request", item: it });
      continue;
    }
    if (it.kind === "tool" && taskList(it)) {
      // The newest task list of a run of steps replaces the one before.
      const prev = out.findIndex((b) => b.type === "tasks" && b.item.turn === it.turn);
      if (prev >= 0) out.splice(prev, 1);
      out.push({ type: "tasks", item: it, key: `tasks-${it.turn}` });
      steps = null;
      continue;
    }
    const isStep = it.kind === "tool" || it.kind === "thinking";
    if (isStep) {
      if (!steps || (steps[0].turn !== it.turn && it.turn)) {
        steps = [];
        out.push({ type: "steps", items: steps, key: `steps-${it.key}` });
      }
      steps.push(it);
      continue;
    }
    steps = null;
    const rt = it.kind === "user" ? it.data.extra?.routine : undefined;
    if (rt) {
      const block: Block = { type: "routine", item: it, folded: [] };
      out.push(block);
      if (it.data.extra?.quiet) quietTurn = { turn: it.turn ?? "", block };
      continue;
    }
    if (quietTurn && it.turn && it.turn === quietTurn.turn) {
      // A routine run with no news: its answer stays folded in the marker.
      (quietTurn.block as { folded: ConvItem[] }).folded.push(it);
      continue;
    }
    if (it.kind === "user") out.push({ type: "user", item: it });
    else if (it.kind === "text") out.push({ type: "text", item: it });
    else if (it.kind === "files") out.push({ type: "files", item: it });
    else if (it.kind === "error") out.push({ type: "error", item: it });
    else out.push({ type: "notice", item: it });
  }
  return out;
}

/** Markdown, rendered again only when its text changes: the chat draws
 *  itself anew with every event. */
function Markdown({ text, class: cls = "cv-bubble cv-md" }: { text: string; class?: string }) {
  const html = useMemo(() => renderMessage(text, []), [text]);
  return <div class={cls} dangerouslySetInnerHTML={{ __html: html }} />;
}

function BlockView({ b, session }: { b: Block; session: Session }) {
  switch (b.type) {
    case "date":
      return <div class="cv-date">{longTime(b.at)}</div>;
    case "user":
      return <UserMessage item={b.item} session={session} />;
    case "routine":
      return <RoutineMarker item={b.item} folded={b.folded} />;
    case "request":
      return <RequestCard item={b.item} session={session} />;
    case "tasks":
      return <TaskCard item={b.item} />;
    case "text":
      return (
        <div class="cv-agent">
          <Markdown text={b.item.data.text ?? ""} class={`cv-bubble cv-md ${b.item.status === "running" ? "cv-cursor" : ""}`} />
        </div>
      );
    case "files":
      return (
        <div class="cv-agent">
          {b.item.data.text && <Markdown text={b.item.data.text} />}
          <FileList sessionId={session.id} files={b.item.data.files ?? []} agent />
        </div>
      );
    case "steps":
      return <Steps items={b.items} sessionId={session.id} />;
    case "error":
      return (
        <div class="cv-error">
          <Icon name="alert" size={16} />
          <span>{b.item.data.text}</span>
        </div>
      );
    case "notice":
      return (
        <div class="cv-notice">
          <Icon name={b.item.data.text === "Stopped" ? "stop" : "refresh"} size={13} />
          {b.item.data.text}
        </div>
      );
  }
}

function RoutineMarker({ item, folded }: { item: ConvItem; folded: ConvItem[] }) {
  const [open, setOpen] = useState(false);
  const rt = item.data.extra!.routine!;
  const quiet = item.data.extra?.quiet;
  const src =
    rt.source === "webhook" || rt.source === "plugin" ? `${rt.source}${rt.event ? " " + rt.event : ""}` : rt.source === "test" ? "test run" : "scheduled";
  return (
    <div class="cv-routine">
      <button class="cv-routine-head" onClick={() => setOpen((o) => !o)}>
        <Icon name={rt.source === "test" ? "clock" : triggerIcon(rt.source)} size={14} class={item.status === "queued" ? "" : "cv-ok"} />
        <b>{rt.name}</b>
        <span>· {src}</span>
        {item.status === "queued" && <span>· waiting</span>}
        {item.data.extra?.fresh && <span title="The agent started this run in a new conversation: it does not know what is above">· fresh conversation</span>}
        {rt.fresh && !item.data.extra?.fresh && item.turn && (
          <span title="No fresh conversation: the agent still had work running in the background, or its pod started before this was available (restart it)">
            · conversation continued
          </span>
        )}
        {quiet && <span>· no update</span>}
        <span>· {shortTime(item.created_at)}</span>
        <Icon name={open ? "chevronDown" : "chevronRight"} size={13} />
      </button>
      {open && (
        <div class="cv-routine-body">
          <div class="cv-routine-instr">{rt.instruction}</div>
          {folded.filter((f) => f.kind === "text").map((f) => (
            <Markdown key={f.key} text={f.data.text ?? ""} />
          ))}
        </div>
      )}
    </div>
  );
}

type ItemFile = NonNullable<ConvItem["data"]["files"]>[number];

function fileSize(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1024) return `${Math.round(n / 1024)} KB`;
  return `${n} B`;
}

/** Attachments: images inline (tap for full size), anything else a download. */
function FileList({ sessionId, files, agent, small }: { sessionId: string; files: ItemFile[]; agent?: boolean; small?: boolean }) {
  const url = (f: ItemFile) => `/api/v1/sessions/${sessionId}/files/${f.id}`;
  const [preview, setPreview] = useState<ItemFile | null>(null);
  const chip = (f: ItemFile, icon: string) => (
    <>
      <Icon name={icon} size={16} />
      <span>{f.name}</span>
      {agent && <span class="size">{fileSize(f.size)}</span>}
    </>
  );
  return (
    <div class={`cv-files ${agent ? "agent" : ""} ${small ? "small" : ""}`} onClick={(e) => e.stopPropagation()}>
      {files.map((f) => {
        if (f.expired)
          return (
            <span key={f.id} class="cv-file expired" title="This file was removed for its age">
              <Icon name="file" size={16} />
              <span>{f.name}</span>
              <span class="size">expired</span>
            </span>
          );
        switch (previewKind(f.content_type, f.name)) {
          case "image":
            return (
              <a key={f.id} class="cv-file image" href={url(f)} target="_blank" rel="noopener">
                <img src={url(f)} alt={f.name} loading="lazy" />
              </a>
            );
          case "video":
            return <VideoFile key={f.id} src={url(f)} name={f.name} size={f.size} />;
          case "audio":
            return (
              <div key={f.id} class="cv-audio">
                <span>{f.name}</span>
                <audio src={url(f)} controls preload="metadata" />
              </div>
            );
          case "pdf":
            return (
              <a key={f.id} class="cv-file" href={url(f)} target="_blank" rel="noopener">
                {chip(f, "file")}
              </a>
            );
          case "text":
            return (
              <button key={f.id} type="button" class="cv-file" onClick={() => setPreview(f)}>
                {chip(f, "eye")}
              </button>
            );
          default:
            return (
              <a key={f.id} class="cv-file" href={url(f)} download={f.name}>
                {chip(f, "file")}
              </a>
            );
        }
      })}
      {preview && <TextPreview name={preview.name} url={url(preview)} size={preview.size} onClose={() => setPreview(null)} />}
    </div>
  );
}

function UserMessage({ item, session }: { item: ConvItem; session: Session }) {
  const files = item.data.files ?? [];
  if (item.data.source === "chat") {
    const msgs = parseChatPrompt(item.data.text ?? "");
    if (msgs.length) return <ChatMarker item={item} msgs={msgs} />;
  }
  return (
    <div class="cv-user">
      {files.length > 0 && <FileList sessionId={session.id} files={files} />}
      {item.data.text && <div class="cv-bubble">{item.data.text}</div>}
    </div>
  );
}

/** One chat message as the runner hands it to the agent (see the runner's
 *  Chat.prompt): "--- chat "name" · message #id · from who · address[ · in
 *  reply to #n]" followed by the text. */
export type ChatPromptMsg = { chat: string; id: string; from: string; address: string; replyTo?: string; text: string };

export function parseChatPrompt(text: string): ChatPromptMsg[] {
  // the closing instructions after the last message are for the agent
  let body = text;
  for (const tail of ["\n\nAnswer in the chat with the chat_send tool", "\n\nIf you have something to add, post it with the chat_send tool"]) {
    const i = body.lastIndexOf(tail);
    if (i >= 0) body = body.slice(0, i);
  }
  const out: ChatPromptMsg[] = [];
  const parts = body.split(/\n--- chat /).slice(1);
  for (const part of parts) {
    const nl = part.indexOf("\n");
    const head = nl >= 0 ? part.slice(0, nl) : part;
    const m = head.match(/^"(.*)" · message #(\d+) · from (.+?) · (addressed to you: please answer|@everyone: everyone is asked to answer|to everyone: answer only if you have something to add)(?: · in reply to #(\d+))?$/);
    if (!m) return [];
    const address = m[4].startsWith("addressed") ? "to you" : m[4].startsWith("@everyone") ? "@everyone" : "to everyone";
    out.push({ chat: m[1], id: m[2], from: m[3], address, replyTo: m[5], text: (nl >= 0 ? part.slice(nl + 1) : "").trim() });
  }
  return out;
}

/** A chat message handed to the agent: a one-line marker like a routine
 *  run's, the message itself folded under it. */
function ChatMarker({ item, msgs }: { item: ConvItem; msgs: ChatPromptMsg[] }) {
  const [open, setOpen] = useState(false);
  const first = msgs[0];
  const chats = [...new Set(msgs.map((m) => m.chat))];
  const who = [...new Set(msgs.map((m) => m.from.replace(/ \(@[^)]*\)$/, "")))];
  return (
    <div class="cv-routine cv-chatmsg">
      <button class="cv-routine-head" onClick={() => setOpen((o) => !o)} title={open ? "Hide the message" : "Show the message"}>
        <Icon name="chats" size={14} class="cv-ok" />
        <b>{chats.join(", ")}</b>
        <span>· {who.join(", ")}</span>
        <span>· {msgs.length === 1 ? `#${first.id}` : `${msgs.length} messages`}</span>
        {msgs.some((m) => m.address !== "to everyone") && <span>· {msgs.some((m) => m.address === "to you") ? "to this agent" : "@everyone"}</span>}
        <span>· {shortTime(item.created_at)}</span>
        <Icon name={open ? "chevronDown" : "chevronRight"} size={13} />
      </button>
      {open && (
        <div class="cv-routine-body">
          {msgs.map((m) => (
            <div key={m.id} class="cv-chatmsg-msg">
              <div class="cv-chatmsg-meta">
                {m.from} · #{m.id}
                {m.replyTo && <> · reply to #{m.replyTo}</>}
                {chats.length > 1 && <> · {m.chat}</>}
              </div>
              <div class="cv-md" dangerouslySetInnerHTML={{ __html: renderMessage(m.text, []) }} />
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

const toolIcon: Record<string, string> = { command: "terminal", edit: "pencil", read: "eye", search: "search", web: "globe", task: "tasks", mcp: "plug", other: "wrench" };
const toolVerb: Record<string, string> = { command: "Ran", edit: "Edited", read: "Read", search: "Searched", web: "Fetched", task: "", mcp: "Used", other: "Used" };

function stepTitle(it: ConvItem): string {
  if (it.kind === "thinking") return it.status === "running" ? "Thinking" : "Thought";
  if (it.kind === "text") return (it.data.text ?? "").split("\n")[0].slice(0, 120) || "Sub-agent";
  const t = it.data.tool;
  return t?.title || t?.name || "Tool";
}

/** The work behind an agent's chat message: the steps of its turn. */
export function TurnSteps({ sessionId, turn }: { sessionId: string; turn: string }) {
  const [items, setItems] = useState<ConvItem[] | null>(null);
  useEffect(() => {
    let live = true;
    api
      .chatTurn(sessionId, turn)
      .then((r) => live && setItems(r.items.filter((it) => it.kind === "tool" || it.kind === "thinking")))
      .catch(() => live && setItems([]));
    return () => {
      live = false;
    };
  }, [sessionId, turn]);
  if (!items?.length) return null;
  return <Steps items={items} sessionId={sessionId} />;
}

function Steps({ items, sessionId }: { items: ConvItem[]; sessionId: string }) {
  // Pictures the agent looked at stay visible while the steps are folded.
  const seen = items.flatMap((it) => (it.kind === "tool" ? (it.data.files ?? []) : []));
  const running = items.find((it) => it.status === "running");
  const [open, setOpen] = useState(false);
  const failed = items.filter((it) => it.status === "failed").length;
  const agents = items.filter(isSubAgent);
  // One left in the background works on after its tool call returned.
  const agentAtWork = agents.find((it) => it.sub?.running);
  const tools = items.filter((it) => it.kind === "tool");
  const first = new Date(items[0].created_at).getTime();
  const last = Math.max(...items.map((it) => Math.max(new Date(it.updated_at).getTime(), it.sub ? new Date(it.sub.updated_at).getTime() : 0)));
  const secs = Math.max(0, Math.round((last - first) / 1000));
  const duration = secs >= 60 ? `${Math.floor(secs / 60)}m ${secs % 60}s` : `${secs}s`;
  let label: string;
  if (running) label = running.kind === "tool" ? `${toolVerb[running.data.tool?.kind ?? "other"] ? "Running" : ""} ${stepTitle(running)}`.trim() : stepTitle(running);
  else if (tools.length === 0) label = "Thought it through";
  else label = `Worked through ${tools.length} step${tools.length === 1 ? "" : "s"}`;
  if (agents.length > 1 || (agents.length && !running)) label += ` · ${agents.length} sub-agent${agents.length === 1 ? "" : "s"}`;
  return (
    <div class="cv-steps">
      <button class="cv-steps-head" onClick={() => setOpen((o) => !o)}>
        {running || agentAtWork ? <span class="cv-spin" /> : failed ? <Icon name="alert" size={16} class="cv-bad" /> : <Icon name="check" size={16} class="cv-ok" />}
        <span class="label">{label}</span>
        <span class="count">{running || agentAtWork ? "" : duration}</span>
        <Icon name={open ? "chevronDown" : "chevronRight"} size={15} />
      </button>
      {seen.length > 0 && !open && <FileList sessionId={sessionId} files={seen} agent small />}
      {open && (
        <div class="cv-step-list">
          {items.map((it) => (
            <Step key={it.key} it={it} sessionId={sessionId} />
          ))}
        </div>
      )}
    </div>
  );
}

/** A tool call that started a sub-agent. */
function isSubAgent(it: ConvItem): boolean {
  const name = it.data.tool?.name;
  return it.kind === "tool" && (Boolean(it.sub) || name === "Task" || name === "Agent");
}

/** One step, with its input and output once opened. A sub-agent is one step
 *  too: what it did unfolds under it. */
function Step({ it, sessionId }: { it: ConvItem; sessionId: string }) {
  const [open, setOpen] = useState(false);
  const [whole, setWhole] = useState<ConvItem | null>(null);
  const [error, setError] = useState("");
  // Pages bring steps without their bulk; it is fetched on opening, and
  // again when the step changed since.
  const slim = Boolean(it.data.slim);
  useEffect(() => {
    if (!open || !slim) return;
    let live = true;
    setError("");
    api
      .item(sessionId, it.key)
      .then((r) => live && setWhole(r))
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [open, slim, sessionId, it.key, it.updated_at]);
  const full = slim ? whole : it;
  const t = it.data.tool;
  const agent = isSubAgent(it);
  const kind = it.kind === "tool" ? (t?.kind ?? "other") : it.kind === "thinking" ? "thinking" : "sub";
  const icon = it.kind === "thinking" ? "sparkle" : it.kind === "text" || agent ? "bot" : toolIcon[kind] ?? "wrench";
  const verb = it.kind === "tool" ? toolVerb[kind] : "";
  const mono = kind === "command";
  const ft = full?.data.tool;
  return (
    <>
      <div class={`cv-step ${it.status === "failed" ? "failed" : ""}`} onClick={() => setOpen((o) => !o)}>
        {it.status === "running" || it.sub?.running ? <span class="cv-spin" /> : <Icon name={icon} size={15} />}
        <span class="t">
          {agent ? <span class="kind">Sub-agent</span> : verb && <span class="kind">{verb}</span>}
          {mono ? <code>{stepTitle(it)}</code> : stepTitle(it)}
        </span>
        {it.sub && (
          <span class="n">
            {it.sub.steps} step{it.sub.steps === 1 ? "" : "s"}
          </span>
        )}
        {it.status === "failed" && <Icon name="alert" size={14} class="cv-bad" />}
      </div>
      {open && !full && <div class="cv-thinking">{error || "Loading…"}</div>}
      {open && full && it.kind !== "tool" && <div class="cv-thinking">{full.data.text}</div>}
      {open && it.kind === "tool" && agent && <SubAgentSteps parent={it.key} sub={it.sub} sessionId={sessionId} />}
      {open && full && it.kind === "tool" && (
        <div class="cv-step-detail">
          {ft?.input && ft.input !== ft.title && (
            <>
              <span class="lbl">Input</span>
              <pre>{prettyJSON(ft.input)}</pre>
            </>
          )}
          {ft?.output ? (
            <>
              <span class="lbl">{ft.error ? "Error" : "Output"}</span>
              <pre>{ft.output}</pre>
            </>
          ) : (
            <span class="lbl">{it.status === "running" ? "Running…" : "No output"}</span>
          )}
          {(it.data.files ?? []).length > 0 && <FileList sessionId={sessionId} files={it.data.files ?? []} agent />}
        </div>
      )}
    </>
  );
}

/** What a sub-agent did, fetched when its step is opened and kept current. */
function SubAgentSteps({ parent, sub, sessionId }: { parent: string; sub?: SubSteps; sessionId: string }) {
  const [items, setItems] = useState<ConvItem[] | null>(null);
  const [error, setError] = useState("");
  // The count changes with every step. One fetch waits at a time, so a busy
  // sub-agent costs a request per interval and still keeps moving.
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const live = useRef(true);
  const loaded = useRef(false);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
      clearTimeout(timer.current);
    };
  }, []);
  useEffect(() => {
    if (timer.current) return;
    timer.current = setTimeout(
      () => {
        timer.current = undefined;
        api
          .subAgentItems(sessionId, parent)
          .then((r) => {
            if (!live.current) return;
            loaded.current = true;
            setItems(r.items);
            setError("");
          })
          .catch((e) => live.current && setError((e as Error).message));
      },
      loaded.current ? 1000 : 0,
    );
  }, [sessionId, parent, sub?.updated_at]);
  if (!items) return <div class="cv-thinking">{error || "Loading…"}</div>;
  if (!items.length) return null;
  return (
    <div class="cv-sub-steps">
      {items.map((it) => (
        <Step key={it.key} it={it} sessionId={sessionId} />
      ))}
    </div>
  );
}

function prettyJSON(s: string): string {
  if (!s.startsWith("{") && !s.startsWith("[")) return s;
  try {
    return JSON.stringify(JSON.parse(s), null, 2);
  } catch {
    return s;
  }
}

function Working({ session }: { session: Session }) {
  const a = session.activity;
  const detail = a?.state === "tool" ? a.detail : "";
  const [, tick] = useState(0);
  useEffect(() => {
    const t = setInterval(() => tick((n) => n + 1), 1000);
    return () => clearInterval(t);
  }, []);
  const since = session.conversation?.turn_since ? Math.max(0, Math.round((Date.now() - new Date(session.conversation.turn_since).getTime()) / 1000)) : 0;
  return (
    <div class="cv-working">
      <Avatar id={session.id} size={22} />
      {a?.state === "needs_permission" ? <Icon name="alert" size={15} class="cv-warn" /> : <span class="cv-spin" />}
      <span>{a?.state === "needs_permission" ? "Waiting for you" : detail ? "Working:" : "Working…"}</span>
      {detail && <span class="detail">{detail}</span>}
      {since > 2 && <span>{since >= 60 ? `${Math.floor(since / 60)}m ${since % 60}s` : `${since}s`}</span>}
    </div>
  );
}

function StateBanner({ session }: { session: Session }) {
  const [busy, setBusy] = useState(false);
  const start = async () => {
    setBusy(true);
    try {
      await api.startSession(session.id);
    } finally {
      setBusy(false);
    }
  };
  const label: Record<string, string> = {
    creating: "Starting the agent…",
    stopping: "Stopping…",
    restarting: `Restarting the agent${session.state_reason?.startsWith("restarting: ") ? " (" + session.state_reason.slice(12) + ")" : ""}…`,
    stopped: "This agent is stopped. Messages you send wait until it runs again.",
    failed: `The agent failed${session.state_reason ? ": " + session.state_reason : ""}.`,
    deleting: "Deleting…",
  };
  return (
    <div class={`cv-banner ${session.state === "failed" ? "bad" : ""}`}>
      {session.state === "creating" || session.state === "stopping" || session.state === "restarting" ? <span class="cv-spin" /> : <Icon name={session.state === "failed" ? "alert" : "power"} size={17} />}
      <span class="text">{label[session.state] ?? session.state}</span>
      {(session.state === "stopped" || session.state === "failed") && (
        <button class="sh-btn small primary" disabled={busy} onClick={start}>
          <Icon name="play" size={14} /> Start
        </button>
      )}
    </div>
  );
}

function Bottom({ session, queued, working, foreground, onSent }: { session: Session; queued: ConvItem[]; working: boolean; foreground: boolean; onSent: () => void }) {
  const [text, setText] = useState(() => {
    try {
      return localStorage.getItem(draftKey(session.id)) ?? "";
    } catch {
      return "";
    }
  });
  const [files, setFiles] = useState<File[]>([]);
  // Attached files of the unsent message survive too (drafts.ts).
  const filesLoaded = useRef(false);
  useEffect(() => {
    let live = true;
    loadDraft(`session:${session.id}`).then((d) => {
      if (live && d.files.length) setFiles((cur) => (cur.length ? cur : d.files));
      filesLoaded.current = true;
    });
    return () => {
      live = false;
    };
  }, [session.id]);
  useEffect(() => {
    if (filesLoaded.current) saveDraft(`session:${session.id}`, { text: "", files });
  }, [files, session.id]);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  // At most 5 files, each up to MAX_FILE_BYTES (the hub refuses larger ones).
  const addFiles = (list: File[]) => {
    const big = list.find((f) => f.size > MAX_FILE_BYTES);
    if (big) setErr(`${big.name} is larger than ${MAX_FILE_BYTES >> 20} MB`);
    const ok = list.filter((f) => f.size > 0 && f.size <= MAX_FILE_BYTES);
    if (ok.length) setFiles((cur) => [...cur, ...ok].slice(0, 5));
  };
  const [editing, setEditing] = useState<{ key: string; text: string } | null>(null);
  const ta = useRef<HTMLTextAreaElement>(null);
  const fileInput = useRef<HTMLInputElement>(null);

  useEffect(() => {
    try {
      if (text) localStorage.setItem(draftKey(session.id), text);
      else localStorage.removeItem(draftKey(session.id));
    } catch {
      /* ignore */
    }
    const el = ta.current;
    if (el) {
      el.style.height = "auto";
      el.style.height = `${Math.min(el.scrollHeight, window.innerHeight * 0.4)}px`;
    }
  }, [text]);

  const send = async () => {
    if (busy || (!text.trim() && files.length === 0)) return;
    setBusy(true);
    setErr("");
    try {
      await api.sendInput(session.id, text, files);
      setText("");
      setFiles([]);
      onSent();
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
      ta.current?.focus();
    }
  };

  const stop = async () => {
    setErr("");
    try {
      await api.interrupt(session.id);
    } catch (e) {
      setErr((e as Error).message);
    }
  };

  const toBackground = async () => {
    setErr("");
    try {
      await api.background(session.id);
    } catch (e) {
      setErr((e as Error).message);
    }
  };
  // Ctrl+B, as in Claude Code's terminal.
  useEffect(() => {
    if (!foreground) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey && e.key.toLowerCase() === "b") {
        e.preventDefault();
        toBackground();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [foreground, session.id]);

  // What was dictated goes into the field at the cursor; sending stays with the owner.
  const speech = useSpeech((spoken) => {
    const next = insertText(ta.current, text, spoken);
    setText(next.value);
    placeCaret(() => ta.current, next.caret);
  });

  const touch = matchMedia("(pointer: coarse)").matches;
  const empty = !text.trim() && files.length === 0;

  return (
    <div class="cv-bottom">
      <div class="cv-bottom-inner">
        {(err || speech.error) && <div class="cv-error" style={{ marginBottom: 8 }}>{err || speech.error}</div>}
        {queued.length > 0 && (
          <div class="cv-queue">
            <div class="cv-queue-head">
              Queued <span class="muted">· {working ? "sent when the agent is done" : session.state === "running" ? "sending…" : "sent when the agent runs"}</span>
            </div>
            {queued.map((q) => {
              const input = q.data.input ?? "";
              if (editing?.key === q.key)
                return (
                  <div class="cv-queue-item">
                    <textarea rows={2} value={editing.text} onInput={(e) => setEditing({ key: q.key, text: (e.target as HTMLTextAreaElement).value })} />
                    <button
                      class="sh-icon-btn"
                      title="Save"
                      onClick={async () => {
                        try {
                          await api.editInput(session.id, input, editing.text);
                          setEditing(null);
                        } catch (e) {
                          setErr((e as Error).message);
                        }
                      }}
                    >
                      <Icon name="check" size={16} />
                    </button>
                    <button class="sh-icon-btn" title="Cancel edit" onClick={() => setEditing(null)}>
                      <Icon name="x" size={16} />
                    </button>
                  </div>
                );
              return (
                <div class="cv-queue-item">
                  <span class="t">{q.data.text || (q.data.files?.length ? `${q.data.files.length} file(s)` : "")}</span>
                  {working && !q.data.extra?.routine?.fresh && (
                    <button class="sh-btn small" title="Give it to the agent now, during its turn" onClick={() => api.sendNow(session.id, input).catch((e) => setErr((e as Error).message))}>
                      Send now
                    </button>
                  )}
                  <button class="sh-icon-btn" title="Edit" onClick={() => setEditing({ key: q.key, text: q.data.text ?? "" })}>
                    <Icon name="pencil" size={15} />
                  </button>
                  <button
                    class="sh-icon-btn"
                    title="Remove from the queue"
                    onClick={() => api.cancelInput(session.id, input).catch((e) => setErr((e as Error).message))}
                  >
                    <Icon name="x" size={16} />
                  </button>
                </div>
              );
            })}
          </div>
        )}
        {/* Keyed: an error appearing above must not rebuild the field (Preact would reuse this div for it), or the cursor a dictation goes to is lost. */}
        <div class="cv-composer" key="composer">
          <div style={{ flex: 1, minWidth: 0 }}>
            <SpeechStatus speech={speech} />
            {files.length > 0 && (
              <div class="cv-attached">
                {files.map((f, i) => (
                  <span class="cv-file">
                    <Icon name="file" size={15} />
                    <span>{f.name}</span>
                    <button class="sh-icon-btn" style={{ width: 22, height: 22 }} title={`Remove ${f.name}`} onClick={() => setFiles((cur) => cur.filter((_, j) => j !== i))}>
                      <Icon name="x" size={13} />
                    </button>
                  </span>
                ))}
              </div>
            )}
            <div style={{ display: "flex", alignItems: "flex-end", gap: 6 }}>
              <button class="cv-round" title="Attach files" onClick={() => fileInput.current?.click()}>
                <Icon name="plus" size={19} />
              </button>
              <input
                ref={fileInput}
                type="file"
                multiple
                hidden
                onChange={(e) => {
                  addFiles(Array.from((e.target as HTMLInputElement).files ?? []));
                  (e.target as HTMLInputElement).value = "";
                }}
              />
              <textarea
                ref={ta}
                rows={1}
                placeholder={`Message ${session.name}`}
                value={text}
                onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
                onPaste={(e) => {
                  const pasted = Array.from(e.clipboardData?.files ?? []);
                  if (pasted.length) {
                    e.preventDefault();
                    addFiles(pasted);
                  }
                }}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey && !touch && !e.isComposing) {
                    e.preventDefault();
                    send();
                  }
                }}
              />
              <SpeechButton speech={speech} class="cv-round" />
              {foreground && (
                <button class="cv-round" title="Move the running command to the background (Ctrl+B)" onClick={toBackground}>
                  <Icon name="toBackground" size={16} />
                </button>
              )}
              {working && empty ? (
                <button class="cv-round send" title="Stop" onClick={stop}>
                  <Icon name="stop" size={16} />
                </button>
              ) : (
                <button class="cv-round send" title={working ? "Queue message" : "Send"} disabled={empty || busy} onClick={send}>
                  <Icon name="arrowUp" size={18} />
                </button>
              )}
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}

function ContextRing({ used, size }: { used?: number; size?: number }) {
  if (!used || !size) return null;
  const pct = Math.min(1, used / size);
  const r = 7;
  const c = 2 * Math.PI * r;
  return (
    <span class="sh-chip sh-ctx" title={`Context: ${used.toLocaleString()} of ${size.toLocaleString()} tokens`}>
      <svg width="18" height="18" viewBox="0 0 18 18">
        <circle cx="9" cy="9" r={r} stroke="var(--sh-border)" />
        <circle
          cx="9"
          cy="9"
          r={r}
          stroke={pct > 0.85 ? "var(--sh-danger)" : pct > 0.6 ? "var(--sh-warn)" : "var(--sh-fg)"}
          stroke-dasharray={`${c * pct} ${c}`}
          transform="rotate(-90 9 9)"
          stroke-linecap="round"
        />
      </svg>
      {Math.round(pct * 100)}%
    </span>
  );
}

function SessionMenu({ session }: { session: Session }) {
  const [open, setOpen] = useState(false);
  // "Move to project…" turns the menu into the list of projects.
  const [moving, setMoving] = useState(false);
  const projects = useProjects();
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false);
    };
    const key = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    addEventListener("mousedown", close);
    addEventListener("keydown", key);
    return () => {
      removeEventListener("mousedown", close);
      removeEventListener("keydown", key);
    };
  }, [open]);
  useEffect(() => setMoving(false), [open]);
  const act = async (fn: () => Promise<unknown>) => {
    setOpen(false);
    try {
      await fn();
    } catch (e) {
      errorDialog(e);
    }
  };
  const moveTo = (projectId: string) => act(() => api.setSessionProject(session.id, projectId));
  const running = session.state === "running" || session.state === "creating";
  return (
    <div class="sh-menu-wrap" ref={ref}>
      <button class="sh-icon-btn" title="More" onClick={() => setOpen((o) => !o)}>
        <Icon name="more" size={18} />
      </button>
      {open && moving && (
        <div class="sh-menu sh-target-menu" role="menu">
          <div class="rt-hint" style={{ padding: "4px 10px 6px" }}>
            Move {session.name} to
          </div>
          <div class="sh-menu-scroll">
            {[{ id: "", name: "No project" }, ...(projects ?? []).map((p) => ({ id: p.id, name: projectLabel(p, projects) }))].map((p) => (
              <button onClick={() => moveTo(p.id)} disabled={(session.project_id ?? "") === p.id}>
                <span style={{ width: 16, flex: "none" }}>{(session.project_id ?? "") === p.id && <Icon name="check" size={14} />}</span>
                <span class="sh-model-name">{p.name}</span>
              </button>
            ))}
          </div>
          <hr />
          <button
            onClick={() =>
              act(async () => {
                const p = await newProjectPrompt();
                if (p) await api.setSessionProject(session.id, p.id);
              })
            }
          >
            <Icon name="plus" size={16} /> New project…
          </button>
        </div>
      )}
      {open && !moving && (
        <div class="sh-menu">
          {running || session.state === "restarting" ? (
            <button disabled={session.state === "restarting"} onClick={() => act(() => api.restartSession(session.id))}>
              <Icon name="refresh" size={16} /> Restart agent
            </button>
          ) : (
            <button onClick={() => act(() => api.startSession(session.id))}>
              <Icon name="play" size={16} /> Start agent
            </button>
          )}
          <Link href={`/sessions/${session.id}/terminal`}>
            <Icon name="terminal" size={16} /> Terminal
          </Link>
          <Link href={`/sessions/${session.id}/edit`}>
            <Icon name="sliders" size={16} /> Settings
          </Link>
          <button onClick={() => act(() => duplicateAgent(session))}>
            <Icon name="copy" size={16} /> Duplicate agent
          </button>
          {session.origin_id && (
            <button onClick={() => act(() => api.ungroupSession(session.id))} title="Remove this agent and its duplicates from their group">
              <Icon name="scissors" size={16} /> Ungroup
            </button>
          )}
          <button onClick={() => setMoving(true)} disabled={session.state === "deleting"}>
            <Icon name="folder" size={16} /> Move to project…
          </button>
          <hr />
          <button
            class="danger"
            onClick={() =>
              act(async () => {
                if (!(await confirmDialog({ title: `Delete ${session.name}?`, message: "Its workspace and conversation are deleted too.", confirmLabel: "Delete agent", danger: true }))) return;
                await api.deleteSession(session.id);
                navigate("/");
              })
            }
          >
            <Icon name="x" size={16} /> Delete agent
          </button>
        </div>
      )}
    </div>
  );
}

/**
 * Start a new agent with this one's settings. The hub makes the copy, so
 * environment values never pass through the page; the new agent gets its
 * own workspace and conversation, and the memories only if the owner says so.
 */
async function duplicateAgent(session: Session) {
  const { memories } = await api.memories(session.id);
  const answer = await promptCheckDialog({
    title: `Duplicate ${session.name}`,
    message: "A new agent with the same settings, with its own workspace and conversation.",
    label: "Name",
    placeholder: "Empty: the next free number",
    checkLabel: memories.length > 0 ? `Copy its ${memories.length === 1 ? "memory" : `${memories.length} memories`} as well` : undefined,
    confirmLabel: "Duplicate agent",
  });
  if (!answer) return;
  const created = await api.duplicateSession(session.id, { name: answer.value.trim(), memories: answer.checked });
  navigate(`/sessions/${created.id}`);
}

/** The chats an agent is in, kept current by the event stream. */
function useChatsOf(sessionId: string): Chat[] | null {
  const [chats, setChats] = useState<Chat[] | null>(null);
  useEffect(() => {
    const load = () =>
      api
        .chats()
        .then((r) => setChats(r.chats))
        .catch(() => setChats([]));
    load();
    return subscribeChats(
      (id, chat) =>
        setChats((cur) => {
          if (!cur) return cur;
          if (!chat) return cur.filter((c) => c.id !== id);
          return cur.some((c) => c.id === id) ? cur.map((c) => (c.id === id ? chat : c)) : [...cur, chat];
        }),
      () => undefined,
      load,
    );
  }, []);
  return chats && chats.filter((c) => c.members.some((m) => m.session_id === sessionId)).sort((a, b) => a.name.localeCompare(b.name));
}

/** Push notifications for one agent, like the switch in a chat's info. */
function NotifyToggle({ session }: { session: Session }) {
  const [on, setOn] = useState(session.notifications !== false);
  const [err, setErr] = useState("");
  useEffect(() => setOn(session.notifications !== false), [session.id, session.notifications]);
  return (
    <div class="checkbox" style={{ marginTop: 12 }}>
      <input
        id={`notify-${session.id}`}
        type="checkbox"
        checked={on}
        onChange={async (e) => {
          const next = (e.target as HTMLInputElement).checked;
          setOn(next);
          setErr("");
          try {
            await api.setSessionNotifications(session.id, next);
          } catch (x) {
            setOn(!next); // not saved: the box says what the agent still has
            setErr(x instanceof Error ? x.message : String(x));
          }
        }}
      />
      <label for={`notify-${session.id}`} style="margin:0;color:inherit">
        Push notifications: your devices are told when this agent finishes, asks something or fails. Untick to stop them
      </label>
      {err && <div class="error">{err}</div>}
    </div>
  );
}

function InfoPanel({ session, onClose }: { session: Session; onClose: () => void }) {
  const conv = session.conversation ?? {};
  const projects = useProjects();
  const project = projects?.find((p) => p.id === session.project_id);
  const chats = useChatsOf(session.id);
  const pct = conv.context && conv.context_window ? Math.min(100, (conv.context / conv.context_window) * 100) : 0;
  return (
    <aside class="sh-panel">
      <div style={{ display: "flex", alignItems: "center", gap: 10, marginBottom: 14 }}>
        <Avatar id={session.id} size={40} status={agentStatus(session)} />
        <div style={{ flex: 1, minWidth: 0 }}>
          <h3 style={{ margin: 0 }}>{session.name}</h3>
          <div style={{ color: "var(--sh-muted)" }}>@{session.handle}</div>
        </div>
        <button class="sh-icon-btn" onClick={onClose} title="Close">
          <Icon name="x" size={16} />
        </button>
      </div>
      <dl>
        {projects?.length ? (
          <>
            <dt>Project</dt>
            <dd>{project ? <Link href="/projects">{projectLabel(project, projects)}</Link> : "none"}</dd>
          </>
        ) : null}
        <dt>Agent</dt>
        <dd>{agentLabel[session.agent] ?? session.agent}</dd>
        {conv.model && (
          <>
            <dt>Model</dt>
            <dd>{conv.model}</dd>
          </>
        )}
        <dt>State</dt>
        <dd>{session.state}</dd>
        {conv.context_window ? (
          <>
            <dt>Context</dt>
            <dd>
              {(conv.context ?? 0).toLocaleString()} / {conv.context_window.toLocaleString()}
              <div class="sh-meter">
                <span style={{ width: `${pct}%` }} />
              </div>
            </dd>
          </>
        ) : null}
        {(conv.input_tokens || conv.output_tokens) && (
          <>
            <dt>Tokens</dt>
            <dd>
              {(conv.input_tokens ?? 0).toLocaleString()} in · {(conv.output_tokens ?? 0).toLocaleString()} out
            </dd>
          </>
        )}
        {session.repos.length > 0 && (
          <>
            <dt>Repos</dt>
            <dd>{session.repos.map((r) => r.path).join(", ")}</dd>
          </>
        )}
        <dt>Autonomous</dt>
        <dd>{session.autonomous ? "yes" : "no"}</dd>
        {chats && chats.length > 0 && (
          <>
            <dt>Chats</dt>
            <dd class="sh-panel-chats">
              {chats.map((c) => (
                <Link href={`/chats/${c.id}`}>{c.name}</Link>
              ))}
            </dd>
          </>
        )}
      </dl>
      <NotifyToggle session={session} />
      <div style={{ marginTop: 16 }}>
        <RoutineList sessionId={session.id} />
      </div>
      <div style={{ marginTop: 16 }}>
        <Memories session={session} />
      </div>
      {session.persona && (
        <>
          <div style={{ marginTop: 14, color: "var(--sh-muted)" }}>Instructions</div>
          <div class="persona">{session.persona}</div>
        </>
      )}
      <div style={{ display: "flex", gap: 8, marginTop: 16, flexWrap: "wrap" }}>
        <Link href={`/sessions/${session.id}/edit`} class="sh-btn small">
          <Icon name="sliders" size={14} /> Settings
        </Link>
        <Link href={`/sessions/${session.id}/terminal`} class="sh-btn small">
          <Icon name="terminal" size={14} /> Terminal
        </Link>
      </div>
    </aside>
  );
}

/** A task list from a tool call (Claude's TodoWrite, Codex and ACP plans). */
type Task = { text: string; status: "pending" | "in_progress" | "completed" };

function taskList(it: ConvItem): Task[] | null {
  const t = it.data.tool;
  if (!t || t.kind !== "task") return null;
  if (t.name === "TodoWrite" && t.input) {
    try {
      const v = JSON.parse(t.input) as { todos?: { content: string; status: Task["status"]; activeForm?: string }[] };
      if (v.todos?.length) return v.todos.map((x) => ({ text: x.status === "in_progress" && x.activeForm ? x.activeForm : x.content, status: x.status }));
    } catch {
      /* not JSON */
    }
  }
  if (t.name === "plan" && t.output) {
    const out: Task[] = [];
    for (const line of t.output.split("\n")) {
      const m = line.match(/^\s*(?:[-*]\s*)?\[( |x|X|~)\]\s*(.+)$/);
      if (m) out.push({ text: m[2], status: m[1] === " " ? "pending" : m[1] === "~" ? "in_progress" : "completed" });
    }
    if (out.length) return out;
    const lines = t.output.split("\n").map((l) => l.trim()).filter(Boolean);
    if (lines.length > 1) return lines.map((l) => ({ text: l.replace(/^[-*\d.)\s]+/, ""), status: "pending" }));
  }
  return null;
}

function TaskCard({ item }: { item: ConvItem }) {
  const tasks = taskList(item) ?? [];
  const done = tasks.filter((t) => t.status === "completed").length;
  const [open, setOpen] = useState(false);
  const all = done === tasks.length;
  return (
    <div class="cv-steps cv-tasks">
      <button class="cv-steps-head" onClick={() => setOpen((o) => !o)}>
        {all ? <Icon name="check" size={16} class="cv-ok" /> : <span class="cv-ring" style={{ ["--p" as string]: `${(done / Math.max(1, tasks.length)) * 100}%` }} />}
        <span class="label">Tasks</span>
        <span class="count">
          {done}/{tasks.length}
        </span>
        <Icon name={open ? "chevronDown" : "chevronRight"} size={15} />
      </button>
      {open && (
        <div class="cv-step-list">
          {tasks.map((t) => (
            <div class={`cv-task ${t.status}`}>
              {t.status === "completed" ? <Icon name="check" size={14} class="cv-ok" /> : t.status === "in_progress" ? <span class="cv-spin" /> : <span class="cv-box" />}
              <span>{t.text}</span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

/** A permission or a question the agent waits for. */
function RequestCard({ item, session }: { item: ConvItem; session: Session }) {
  const req = item.data.request;
  // Single choice per question, the choices of a multi-select one, and
  // free text ("Other": Claude's question tool always allows one).
  const [answers, setAnswers] = useState<Record<string, string>>({});
  const [multi, setMulti] = useState<Record<string, string[]>>({});
  const [other, setOther] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  if (!req) return null;
  const pending = item.status === "pending";
  const send = async (r: { option?: string; answers?: Record<string, string> }) => {
    setBusy(true);
    setErr("");
    try {
      await api.answerRequest(session.id, req.id, r);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const resp = item.data.response;
  const status = item.status === "cancelled" ? "No longer needed" : resp?.option ? (resp.option === "deny" ? "Denied" : resp.option === "allow_always" ? "Always allowed" : "Allowed") : resp?.answers ? "Answered" : "";
  if (req.kind === "question") {
    const qs = req.questions ?? [];
    // What goes back for a question: the choices (a multi-select joins them
    // with ", ", as Claude Code does) plus any free text.
    const answerOf = (q: (typeof qs)[number]) => {
      const text = (q.options?.length ? other[q.id] : answers[q.id])?.trim() ?? "";
      if (q.multi) return [...(multi[q.id] ?? []), ...(text ? [text] : [])].join(", ");
      return text || (q.options?.length ? (answers[q.id] ?? "") : "");
    };
    return (
      <div class={`cv-request ${pending ? "pending" : ""}`}>
        <div class="cv-request-head">
          <span>{req.title || "A question for you"}</span>
          {pending ? (
            <span class="rt-badge busy">
              <span class="cv-spin" /> Question
            </span>
          ) : (
            <span class="rt-badge">{status}</span>
          )}
        </div>
        {qs.map((q) => {
          const given = resp?.answers?.[q.id] ?? "";
          const isOn = (o: string) =>
            pending ? (q.multi ? (multi[q.id] ?? []).includes(o) : answers[q.id] === o && !other[q.id]) : q.multi ? given.split(", ").includes(o) : given === o;
          const choose = (o: string) => {
            if (q.multi) setMulti((m) => ({ ...m, [q.id]: (m[q.id] ?? []).includes(o) ? (m[q.id] ?? []).filter((x) => x !== o) : [...(m[q.id] ?? []), o] }));
            else {
              setAnswers((a) => ({ ...a, [q.id]: o }));
              setOther((t) => ({ ...t, [q.id]: "" }));
            }
          };
          const custom = !pending && given && !(q.options ?? []).some((o) => isOn(o));
          return (
            <div class="cv-question">
              {q.header && <div class="cv-q-header">{q.header}</div>}
              <div class="cv-q-text">
                {q.question}
                {q.multi && pending && <span class="cv-q-hint"> · pick any number</span>}
              </div>
              {q.options?.length ? (
                <div class="cv-q-options">
                  {q.options.map((o) => (
                    <button class={isOn(o) ? "on" : ""} disabled={!pending || busy} onClick={() => choose(o)}>
                      {q.multi && <span class="cv-q-check">{isOn(o) ? "☑" : "☐"}</span>}
                      {o}
                    </button>
                  ))}
                </div>
              ) : null}
              {pending ? (
                <input
                  class="rt-input"
                  placeholder={q.options?.length ? "Other (optional)" : "Your answer"}
                  value={q.options?.length ? (other[q.id] ?? "") : (answers[q.id] ?? "")}
                  onInput={(e) => {
                    const v = (e.target as HTMLInputElement).value;
                    if (q.options?.length) setOther((t) => ({ ...t, [q.id]: v }));
                    else setAnswers((a) => ({ ...a, [q.id]: v }));
                  }}
                />
              ) : (
                (custom || !q.options?.length) && <div class="cv-q-answer">{given}</div>
              )}
            </div>
          );
        })}
        {err && <div class="cv-error">{err}</div>}
        {pending && (
          <div class="cv-request-actions">
            <button class="sh-btn small primary" disabled={busy || qs.some((q) => !answerOf(q))} onClick={() => send({ answers: Object.fromEntries(qs.map((q) => [q.id, answerOf(q)])) })}>
              Answer
            </button>
            <button class="sh-btn small" disabled={busy} onClick={() => send({ answers: {} })}>
              Skip
            </button>
          </div>
        )}
      </div>
    );
  }
  const t = req.tool;
  return (
    <div class={`cv-request ${pending ? "pending" : ""}`}>
      <div class="cv-request-head">
        <span>{req.title || "Allow this?"}</span>
        {pending ? (
          <span class="rt-badge busy">
            <span class="cv-spin" /> Approval
          </span>
        ) : (
          <span class={`rt-badge ${resp?.option === "deny" ? "bad" : resp?.option ? "ok" : ""}`}>{status}</span>
        )}
      </div>
      {t && (t.input || t.title) && <pre class="cv-request-input">{t.kind === "command" ? t.title || t.input : prettyJSON(t.input || t.title || "")}</pre>}
      {t?.output && <div class="rt-hint">{t.output}</div>}
      {err && <div class="cv-error">{err}</div>}
      {pending && (
        <div class="cv-request-actions">
          {(req.options ?? []).filter((o) => o.kind !== "deny").map((o) => (
            <button class={`sh-btn small ${o.kind === "allow" ? "primary" : ""}`} disabled={busy} onClick={() => send({ option: o.id })}>
              {o.label}
            </button>
          ))}
          <span style={{ flex: 1 }} />
          {(req.options ?? []).filter((o) => o.kind === "deny").map((o) => (
            <button class="sh-btn small" disabled={busy} onClick={() => send({ option: o.id })}>
              {o.label}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

/** The model chip: the current model, a menu of the others. */
function ModelPicker({ session }: { session: Session }) {
  const conv = session.conversation ?? {};
  const [open, setOpen] = useState(false);
  const [err, setErr] = useState("");
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false);
    };
    addEventListener("mousedown", close);
    return () => removeEventListener("mousedown", close);
  }, [open]);
  const models = conv.models ?? [];
  const current = models.find((m) => m.id === conv.model);
  const [q, setQ] = useState("");
  const shown = q ? models.filter((m) => `${m.id} ${m.name ?? ""}`.toLowerCase().includes(q.toLowerCase())) : models;
  // Typed text that is not one of the listed ids can be used as a model id
  // as is (e.g. a specific model version the CLI's list doesn't name).
  const custom = q.trim() && !models.some((m) => m.id === q.trim()) ? q.trim() : "";
  const pick = async (id: string) => {
    setOpen(false);
    setErr("");
    setQ("");
    try {
      await api.setModel(session.id, id);
    } catch (e) {
      // The menu is closed by now: its own line shows only when it is opened again.
      setErr((e as Error).message);
      errorDialog(e, "Cannot switch the model");
    }
  };
  return (
    <div class="sh-menu-wrap" ref={ref}>
      <button class="sh-chip" title="Model" onClick={() => models.length && setOpen((o) => !o)} disabled={!models.length}>
        <b>{current?.name || conv.model}</b>
        {models.length > 0 && <Icon name="chevronDown" size={13} />}
      </button>
      {open && (
        <div class="sh-menu sh-model-menu">
          <input
            class="sh-menu-search"
            placeholder={models.length > 8 ? "Search, or type a model ID" : "Type a model ID"}
            value={q}
            autoFocus={models.length > 8}
            onInput={(e) => setQ((e.target as HTMLInputElement).value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && custom && shown.length === 0) pick(custom);
            }}
          />
          <div class="sh-menu-scroll">
          {custom && (
            <button onClick={() => pick(custom)} title="Switch to this model ID as typed">
              <span style={{ width: 16, flex: "none" }}><Icon name="arrowUp" size={14} /></span>
              <span class="sh-model-name">Use “{custom}” as model ID</span>
            </button>
          )}
          {shown.length === 0 && !custom && <div class="rt-hint" style={{ padding: 8 }}>No model matches.</div>}
          {shown.map((m) => (
            <button onClick={() => pick(m.id)}>
              <span style={{ width: 16, flex: "none" }}>{m.id === conv.model && <Icon name="check" size={14} />}</span>
              <span class="sh-model-name">{m.name || m.id}</span>
            </button>
          ))}
          </div>
          {err && <div class="rt-hint" style={{ padding: 8 }}>{err}</div>}
        </div>
      )}
    </div>
  );
}

/** The agent's memories: what it keeps across conversations. */
function Memories({ session }: { session: Session }) {
  const [list, setList] = useState<import("../api").AgentMemory[] | null>(null);
  const [adding, setAdding] = useState(false);
  const [text, setText] = useState("");
  const [editing, setEditing] = useState<{ id: string; text: string } | null>(null);
  const [err, setErr] = useState("");
  const load = () =>
    api
      .memories(session.id)
      .then((r) => setList(r.memories))
      .catch((e) => setErr((e as Error).message));
  useEffect(() => {
    load();
    const t = setInterval(load, 15000);
    return () => clearInterval(t);
  }, [session.id]);
  const act = async (fn: () => Promise<unknown>) => {
    setErr("");
    try {
      await fn();
      await load();
    } catch (e) {
      setErr((e as Error).message);
    }
  };
  return (
    <div class="rt-list">
      <div class="rt-list-head">
        <span>Memories{list?.length ? ` · ${list.length}` : ""}</span>
        <button class="sh-icon-btn" title="Add a memory" onClick={() => setAdding((a) => !a)}>
          <Icon name="plus" size={17} />
        </button>
      </div>
      {err && <div class="cv-error">{err}</div>}
      {adding && (
        <div class="mem-add">
          <textarea class="rt-input" rows={2} value={text} placeholder="Something the agent should always know" onInput={(e) => setText((e.target as HTMLTextAreaElement).value)} />
          <button
            class="sh-btn small primary"
            disabled={!text.trim()}
            onClick={() =>
              act(async () => {
                await api.addMemory(session.id, text);
                setText("");
                setAdding(false);
              })
            }
          >
            Save
          </button>
        </div>
      )}
      {list?.length === 0 && !adding && <div class="rt-hint">None yet. The agent saves what it should remember, and you can add your own.</div>}
      {list?.map((m) =>
        editing?.id === m.id ? (
          <div class="mem-add">
            <textarea class="rt-input" rows={2} value={editing.text} onInput={(e) => setEditing({ id: m.id, text: (e.target as HTMLTextAreaElement).value })} />
            <button
              class="sh-btn small primary"
              onClick={() =>
                act(async () => {
                  await api.updateMemory(session.id, m.id, editing.text);
                  setEditing(null);
                })
              }
            >
              Save
            </button>
          </div>
        ) : (
          <div class="mem-row">
            <Icon name={m.source === "owner" ? "user" : "sparkle"} size={14} />
            <span class="t">{m.text}</span>
            <button class="sh-icon-btn" title="Edit" onClick={() => setEditing({ id: m.id, text: m.text })}>
              <Icon name="pencil" size={13} />
            </button>
            <button class="sh-icon-btn" title="Forget" onClick={() => act(() => api.deleteMemory(session.id, m.id))}>
              <Icon name="x" size={14} />
            </button>
          </div>
        ),
      )}
    </div>
  );
}

/** What the agent left running in the background, until it reports back. */
function BackgroundChip({ items }: { items: { id: string; title: string }[] }) {
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<Record<string, string> | undefined>();
  const ref = useRef<HTMLDivElement>(null);
  const toggle = () => {
    // On a phone the chip sits mid-header: pin the list across the screen
    // below it instead of hanging it off the chip's right edge.
    const r = ref.current?.getBoundingClientRect();
    setPos(r && innerWidth <= 760 ? { position: "fixed", top: `${r.bottom + 6}px`, left: "12px", right: "12px", minWidth: "0" } : undefined);
    setOpen((o) => !o);
  };
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false);
    };
    addEventListener("mousedown", close);
    return () => removeEventListener("mousedown", close);
  }, [open]);
  return (
    <div class="sh-menu-wrap" ref={ref}>
      <button class="sh-chip sh-bg-chip" title="Running in the background" onClick={toggle}>
        <span class="cv-spin" />
        {items.length}
        <span class="lbl"> in background</span>
      </button>
      {open && (
        <div class="sh-menu" style={pos}>
          <div class="rt-hint" style={{ padding: "4px 10px 6px" }}>
            The agent comes back to these when they finish.
          </div>
          {items.map((b) => (
            <div class="sh-bg-row">
              <span class="cv-spin" />
              <code>{b.title}</code>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
