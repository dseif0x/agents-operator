// Routines: instructions an agent or a chat gets on a schedule, when a
// webhook arrives or when a plugin sends an event. The list and editor live
// in an agent's details panel and on the Routines page, which also shows the
// week ahead.
import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { api, type CalendarEntry, type Chat, type Plugin, type Routine, type RoutineInput, type RoutineRun, type Schedule, type Session } from "../api";
import { Link } from "../router";
import { Avatar } from "./Avatar";
import { Icon } from "./icons";
import { shortTime } from "./format";
import { groupByProject, projectLabel, useProjects } from "../projects";
import { confirmDialog } from "../dialog";

const localTZ = (() => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
})();

const dayNames = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const fullDays = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
/** The days as the week shows them, Monday first like the calendar; a day's number stays its index in dayNames (0 is Sunday). */
const weekOrder = [1, 2, 3, 4, 5, 6, 0];
const monthNames = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

const kinds: { value: Schedule["kind"]; label: string }[] = [
  { value: "daily", label: "Daily" },
  { value: "weekdays", label: "Weekdays" },
  { value: "weekly", label: "Weekly" },
  { value: "monthly", label: "Monthly" },
  { value: "yearly", label: "Yearly" },
  { value: "hourly", label: "Hourly" },
  { value: "every_n_hours", label: "Every n hours" },
  { value: "once", label: "Once" },
  { value: "cron", label: "Custom (cron)" },
];

function todayISO(): string {
  const d = new Date();
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
}

/** The schedule picker: "Weekly on Thu at 08:20", built from chips. */
export function SchedulePicker({ value, onChange }: { value: Schedule; onChange: (s: Schedule) => void }) {
  const set = (patch: Partial<Schedule>) => onChange({ ...value, ...patch });
  const minuteOnly = value.kind === "hourly" || value.kind === "every_n_hours";
  return (
    <div class="rt-picker">
      <div class="rt-chips">
        <span class="rt-clock">
          <Icon name="clock" size={15} />
        </span>
        <select
          value={value.kind}
          onChange={(e) => {
            const kind = (e.target as HTMLSelectElement).value as Schedule["kind"];
            const next: Schedule = { kind, at: value.at ?? "09:00", tz: value.tz ?? localTZ };
            if (kind === "weekly") next.days = value.days?.length ? value.days : [new Date().getDay()];
            if (kind === "monthly") next.day = value.day ?? new Date().getDate();
            if (kind === "yearly") {
              next.month = value.month ?? new Date().getMonth() + 1;
              next.day = value.day ?? new Date().getDate();
            }
            if (kind === "every_n_hours") next.every = value.every ?? 2;
            if (kind === "once") next.date = value.date ?? todayISO();
            if (kind === "cron") next.cron = value.cron ?? "0 9 * * 1-5";
            onChange(next);
          }}
        >
          {kinds.map((k) => (
            <option value={k.value}>{k.label}</option>
          ))}
        </select>
        {value.kind === "weekly" && (
          <>
            <span class="rt-word">on</span>
            <span class="rt-days">
              {weekOrder.map((i) => (
                <button
                  type="button"
                  class={value.days?.includes(i) ? "on" : ""}
                  title={fullDays[i]}
                  aria-pressed={!!value.days?.includes(i)}
                  onClick={() => {
                    const cur = value.days ?? [];
                    const next = cur.includes(i) ? cur.filter((x) => x !== i) : [...cur, i].sort();
                    if (next.length) set({ days: next });
                  }}
                >
                  {dayNames[i].slice(0, 2)}
                </button>
              ))}
            </span>
          </>
        )}
        {value.kind === "monthly" && (
          <>
            <span class="rt-word">on day</span>
            <input type="number" min={1} max={31} value={value.day ?? 1} onInput={(e) => set({ day: Number((e.target as HTMLInputElement).value) })} />
          </>
        )}
        {value.kind === "yearly" && (
          <>
            <span class="rt-word">on</span>
            <select value={value.month ?? 1} onChange={(e) => set({ month: Number((e.target as HTMLSelectElement).value) })}>
              {monthNames.map((m, i) => (
                <option value={i + 1}>{m}</option>
              ))}
            </select>
            <input type="number" min={1} max={31} value={value.day ?? 1} onInput={(e) => set({ day: Number((e.target as HTMLInputElement).value) })} />
          </>
        )}
        {value.kind === "every_n_hours" && (
          <>
            <span class="rt-word">every</span>
            <input type="number" min={1} max={23} value={value.every ?? 2} onInput={(e) => set({ every: Number((e.target as HTMLInputElement).value) })} />
            <span class="rt-word">hours</span>
          </>
        )}
        {value.kind === "once" && (
          <>
            <span class="rt-word">on</span>
            <input type="date" value={value.date ?? todayISO()} onInput={(e) => set({ date: (e.target as HTMLInputElement).value })} />
          </>
        )}
        {value.kind === "cron" ? (
          <input class="rt-cron" value={value.cron ?? ""} placeholder="m h dom mon dow" onInput={(e) => set({ cron: (e.target as HTMLInputElement).value })} />
        ) : minuteOnly ? (
          <>
            <span class="rt-word">at minute</span>
            <input
              type="number"
              min={0}
              max={59}
              value={Number((value.at ?? "00:00").split(":")[1])}
              onInput={(e) => set({ at: `00:${String((e.target as HTMLInputElement).value).padStart(2, "0")}` })}
            />
          </>
        ) : (
          <>
            <span class="rt-word">at</span>
            <input type="time" value={value.at ?? "09:00"} onInput={(e) => set({ at: (e.target as HTMLInputElement).value })} />
          </>
        )}
      </div>
      <div class="rt-hint">
        {describe(value)} · {value.tz || "UTC"}
        {value.tz !== localTZ && (
          <button type="button" class="rt-link" onClick={() => set({ tz: localTZ })}>
            use {localTZ}
          </button>
        )}
      </div>
    </div>
  );
}

/** The schedule in words, as the hub says it. */
export function describe(s: Schedule): string {
  const at = s.at ?? "09:00";
  switch (s.kind) {
    case "once":
      return `Once on ${s.date} at ${at}`;
    case "hourly":
      return `Every hour at :${at.split(":")[1]}`;
    case "every_n_hours":
      return `Every ${s.every} hours at :${at.split(":")[1]}`;
    case "daily":
      return `Every day at ${at}`;
    case "weekdays":
      return `Weekdays at ${at}`;
    case "weekly":
      return `Every ${(s.days ?? []).map((d) => fullDays[d]).join(", ")} at ${at}`;
    case "monthly":
      return `Monthly on day ${s.day} at ${at}`;
    case "yearly":
      return `Yearly on ${monthNames[(s.month ?? 1) - 1]} ${s.day} at ${at}`;
    case "cron":
      return `Cron ${s.cron}`;
  }
}

const runLabel: Record<RoutineRun["status"], string> = {
  queued: "Waiting",
  running: "Running",
  succeeded: "Done",
  failed: "Failed",
  interrupted: "Stopped",
  sent: "Posted",
};

export function RunBadge({ run }: { run: RoutineRun }) {
  const cls = run.status === "failed" ? "bad" : run.status === "succeeded" || run.status === "sent" ? "ok" : run.status === "interrupted" ? "" : "busy";
  return (
    <span class={`rt-badge ${cls}`}>
      {run.status === "running" || run.status === "queued" ? <span class="cv-spin" /> : <Icon name={cls === "bad" ? "x" : cls === "ok" ? "check" : "stop"} size={12} />}
      {run.quiet ? "No update" : runLabel[run.status]}
    </span>
  );
}

/** The routines of one agent or chat, with an editor. */
export function RoutineList({ sessionId, chatId }: { sessionId?: string; chatId?: string }) {
  const [routines, setRoutines] = useState<Routine[] | null>(null);
  const [editing, setEditing] = useState<Routine | "new" | null>(null);
  const [err, setErr] = useState("");
  const load = () =>
    api
      .routines({ session: sessionId, chat: chatId })
      .then((r) => setRoutines(r.routines))
      .catch((e) => setErr((e as Error).message));
  useEffect(() => {
    load();
  }, [sessionId, chatId]);
  if (editing)
    return (
      <RoutineEditor
        routine={editing === "new" ? null : editing}
        target={{ session_id: sessionId, chat_id: chatId }}
        onDone={() => {
          setEditing(null);
          load();
        }}
      />
    );
  return (
    <div class="rt-list">
      <div class="rt-list-head">
        <span>Routines</span>
        <button class="sh-icon-btn" title="New routine" onClick={() => setEditing("new")}>
          <Icon name="plus" size={17} />
        </button>
      </div>
      {err && <div class="cv-error">{err}</div>}
      {routines?.length === 0 && (
        <button class="rt-empty" onClick={() => setEditing("new")}>
          <Icon name="clock" size={16} />
          <span>Run something on a schedule, when a webhook arrives or when a plugin sends an event</span>
        </button>
      )}
      {routines?.map((r) => (
        <RoutineRow r={r} onOpen={() => setEditing(r)} onChanged={load} onError={setErr} />
      ))}
    </div>
  );
}

function RoutineRow({ r, onOpen, onChanged, onError }: { r: Routine; onOpen: () => void; onChanged: () => void; onError: (msg: string) => void }) {
  const sub = `${r.describe}${r.enabled && r.next_run_at ? ` · next ${shortTime(r.next_run_at)}` : ""}`;
  return (
    <div
      class="rt-row"
      role="button"
      tabIndex={0}
      onClick={onOpen}
      onKeyDown={(e) => {
        // The row's own keys only: the switch in it answers for itself.
        if (e.target !== e.currentTarget || (e.key !== "Enter" && e.key !== " ")) return;
        e.preventDefault();
        onOpen();
      }}
    >
      <Icon name={triggerIcon(r.trigger)} size={16} class={r.enabled ? "cv-ok" : ""} />
      <div class="rt-row-body">
        <div class="rt-row-name" title={r.name}>
          {r.name}
        </div>
        <div class="rt-row-sub" title={sub}>
          {sub}
        </div>
      </div>
      {r.last_run && <RunBadge run={r.last_run} />}
      <Toggle
        on={r.enabled}
        label={`${r.name} enabled`}
        onChange={async (on) => {
          onError("");
          try {
            await api.updateRoutine(r.id, { enabled: on });
            onChanged();
          } catch (e) {
            onError((e as Error).message);
          }
        }}
      />
    </div>
  );
}

function Toggle({ on, label, onChange }: { on: boolean; label: string; onChange: (on: boolean) => void }) {
  return (
    <button
      type="button"
      class={`rt-toggle ${on ? "on" : ""}`}
      role="switch"
      aria-checked={on}
      aria-label={label}
      onClick={(e) => {
        e.stopPropagation();
        onChange(!on);
      }}
    >
      <span />
    </button>
  );
}

export function triggerIcon(trigger: string) {
  return trigger === "webhook" ? "plug" : trigger === "plugin" ? "bell" : "clock";
}

type Filter = { path: string; value: string };

/** Filters: fields of the webhook body or the plugin event that must have a value. */
function FiltersEditor({ filters, onChange, paths, pathPlaceholder, valuePlaceholder }: { filters: Filter[]; onChange: (f: Filter[]) => void; paths?: string[]; pathPlaceholder: string; valuePlaceholder: string }) {
  const listId = useMemo(() => `rt-paths-${Math.random().toString(36).slice(2)}`, []);
  return (
    <>
      <label class="rt-label">Filters (optional)</label>
      {paths && paths.length > 0 && (
        <datalist id={listId}>
          {paths.map((p) => (
            <option value={p} />
          ))}
        </datalist>
      )}
      {filters.map((f, i) => (
        <div class="rt-filter">
          <input
            class="rt-input"
            value={f.path}
            placeholder={pathPlaceholder}
            list={paths?.length ? listId : undefined}
            onInput={(e) => onChange(filters.map((x, j) => (j === i ? { ...x, path: (e.target as HTMLInputElement).value } : x)))}
          />
          <span>=</span>
          <input class="rt-input" value={f.value} placeholder={valuePlaceholder} onInput={(e) => onChange(filters.map((x, j) => (j === i ? { ...x, value: (e.target as HTMLInputElement).value } : x)))} />
          <button type="button" class="sh-icon-btn" title="Remove filter" onClick={() => onChange(filters.filter((_, j) => j !== i))}>
            <Icon name="x" size={14} />
          </button>
        </div>
      ))}
      <button type="button" class="rt-link" onClick={() => onChange([...filters, { path: "", value: "" }])}>
        + Add a filter
      </button>
    </>
  );
}

/** The batch windows offered; any other number of seconds (up to an hour) is "Custom". */
const BATCH_OPTIONS: { seconds: number; label: string }[] = [
  { seconds: 0, label: "No: a run per event" },
  { seconds: 30, label: "30 seconds" },
  { seconds: 60, label: "1 minute" },
  { seconds: 120, label: "2 minutes" },
  { seconds: 300, label: "5 minutes" },
  { seconds: 900, label: "15 minutes" },
  { seconds: 3600, label: "1 hour" },
];

/** A plugin routine's plugin, event type, filters and batch window. */
function PluginTrigger(props: {
  plugins: Plugin[] | null;
  pluginId: string;
  onPlugin: (id: string) => void;
  eventType: string;
  onEventType: (t: string) => void;
  filters: Filter[];
  onFilters: (f: Filter[]) => void;
  batch: number;
  onBatch: (s: number) => void;
}) {
  const [custom, setCustom] = useState(!BATCH_OPTIONS.some((o) => o.seconds === props.batch));
  if (props.plugins === null) return <div class="rt-hook rt-hint">Loading plugins…</div>;
  if (props.plugins.length === 0)
    return (
      <div class="rt-hook rt-hint">
        No plugins yet. Add a plugin in <Link href="/account">Settings</Link> first.
      </div>
    );
  const plugin = props.plugins.find((p) => p.id === props.pluginId);
  const events = plugin?.events ?? [];
  // Paths into the event: the fixed fields and the data keys of the
  // examples (the chosen event type's, else all of them).
  const chosen = events.filter((t) => !props.eventType || t.type === props.eventType);
  const dataKeys = [...new Set(chosen.flatMap((t) => Object.keys(t.example?.data ?? {})))];
  const paths = ["subject", "type", ...dataKeys.map((k) => `data.${k}`)];
  const firstKey = dataKeys[0];
  const firstValue = firstKey !== undefined ? chosen.map((t) => t.example?.data?.[firstKey]).find((v) => v !== undefined) : undefined;
  return (
    <div class="rt-hook">
      <label class="rt-label">Plugin</label>
      <select class="rt-input" value={props.pluginId} onChange={(e) => props.onPlugin((e.target as HTMLSelectElement).value)}>
        {!plugin && <option value="">Pick a plugin</option>}
        {props.plugins.map((p) => (
          <option value={p.id}>
            {p.name}
            {p.title && p.title !== p.name ? ` (${p.title})` : ""}
            {!p.registered ? " · not connected yet" : !p.online ? " · offline" : ""}
          </option>
        ))}
      </select>
      {plugin && !plugin.registered && <div class="rt-hint">This plugin hasn't connected yet, so its event types are unknown: the routine listens to any event.</div>}
      <label class="rt-label">Event type</label>
      <select class="rt-input" value={props.eventType} onChange={(e) => props.onEventType((e.target as HTMLSelectElement).value)}>
        <option value="">Any event</option>
        {events.map((t) => (
          <option value={t.type}>{t.title ? `${t.title} (${t.type})` : t.type}</option>
        ))}
        {props.eventType && !events.some((t) => t.type === props.eventType) && <option value={props.eventType}>{props.eventType}</option>}
      </select>
      {chosen.length === 1 && chosen[0].description && <div class="rt-hint">{chosen[0].description}</div>}
      <FiltersEditor
        filters={props.filters}
        onChange={props.onFilters}
        paths={paths}
        pathPlaceholder={firstKey !== undefined ? `data.${firstKey}` : "subject"}
        valuePlaceholder={typeof firstValue === "string" || typeof firstValue === "number" || typeof firstValue === "boolean" ? String(firstValue) : "value"}
      />
      <div class="rt-hint">Paths into the event: {paths.join(", ")}.</div>
      <label class="rt-label">Collect events for</label>
      <div class="rt-chips">
        <select
          value={custom ? "custom" : String(props.batch)}
          onChange={(e) => {
            const v = (e.target as HTMLSelectElement).value;
            setCustom(v === "custom");
            if (v !== "custom") props.onBatch(Number(v));
          }}
        >
          {BATCH_OPTIONS.map((o) => (
            <option value={String(o.seconds)}>{o.label}</option>
          ))}
          <option value="custom">Custom</option>
        </select>
        {custom && (
          <>
            <input type="number" min={0} max={3600} value={props.batch} onInput={(e) => props.onBatch(Math.max(0, Math.min(3600, Math.round(Number((e.target as HTMLInputElement).value) || 0))))} />
            <span class="rt-word">seconds (up to 3600)</span>
          </>
        )}
      </div>
      <div class="rt-hint">
        {props.batch > 0
          ? "The first matching event opens the window; everything that matches until it closes goes into one run (up to 50 events)."
          : "Every matching event is its own run."}
      </div>
      <div class="rt-hint">
        The instruction can use <code>{"{{subject}}"}</code>, <code>{"{{text}}"}</code>, <code>{"{{type}}"}</code> and <code>{"{{data.<key>}}"}</code>
        {props.batch > 0 ? " (from the first event)" : ""}. The agent gets the events below the instruction either way.
      </div>
    </div>
  );
}

/** Create or edit one routine. */
export function RoutineEditor({ routine, target, onDone }: { routine: Routine | null; target: { session_id?: string; chat_id?: string }; onDone: () => void }) {
  const [name, setName] = useState(routine?.name ?? "");
  const [instruction, setInstruction] = useState(routine?.instruction ?? "");
  const [trigger, setTrigger] = useState<Routine["trigger"]>(routine?.trigger ?? "schedule");
  const [schedule, setSchedule] = useState<Schedule>(routine?.schedule ?? { kind: "weekdays", at: "09:00", tz: localTZ });
  const [eventType, setEventType] = useState(routine?.event_type ?? "");
  const [filters, setFilters] = useState(routine?.filters ?? []);
  const [pluginId, setPluginId] = useState(routine?.plugin_id ?? "");
  const [batch, setBatch] = useState(routine?.batch_seconds ?? 0);
  const [fresh, setFresh] = useState(routine?.fresh ?? false);
  // The Routines page opens an existing routine without a target.
  const forAgent = Boolean(routine ? routine.session_id : target.session_id);
  const [plugins, setPlugins] = useState<Plugin[] | null>(null);
  const [secret, setSecret] = useState(routine?.secret ?? "");
  const [saved, setSaved] = useState<Routine | null>(routine);
  const [runs, setRuns] = useState<RoutineRun[]>([]);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [note, setNote] = useState("");

  const loadRuns = (id: string) => api.routineRuns(id).then((r) => setRuns(r.runs)).catch(() => undefined);
  useEffect(() => {
    if (saved) loadRuns(saved.id);
  }, [saved?.id]);
  useEffect(() => {
    api
      .plugins()
      .then((r) => setPlugins(r.plugins))
      .catch(() => setPlugins([]));
  }, []);

  // Webhook and plugin event types are different things: switching between
  // them starts over. A new plugin routine starts with the first plugin.
  const pickTrigger = (t: Routine["trigger"]) => {
    if (t === trigger) return;
    if (t !== "schedule" && trigger !== "schedule") setEventType(t === routine?.trigger ? (routine?.event_type ?? "") : "");
    if (t === "plugin" && !pluginId && plugins?.length) setPluginId(plugins[0].id);
    setTrigger(t);
  };
  const pickPlugin = (id: string) => {
    setPluginId(id);
    const p = plugins?.find((x) => x.id === id);
    if (eventType && !p?.events.some((t) => t.type === eventType)) setEventType("");
  };

  const save = async () => {
    setBusy(true);
    setErr("");
    const body: RoutineInput = { name, instruction, trigger, schedule: trigger === "schedule" ? schedule : undefined, event_type: eventType, filters };
    if (trigger === "plugin") {
      body.plugin_id = pluginId;
      body.batch_seconds = batch;
    }
    if (forAgent) body.fresh = fresh;
    try {
      const r = saved ? await api.updateRoutine(saved.id, body) : await api.createRoutine({ ...body, ...target });
      setSaved(r);
      if (r.secret) setSecret(r.secret);
      setNote("Saved");
      setTimeout(() => setNote(""), 1500);
      if (!saved && r.trigger !== "webhook") onDone();
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const hookURL = saved?.webhook_path ? `${location.origin}${saved.webhook_path}` : "";
  const copy = (text: string) => navigator.clipboard?.writeText(text).then(() => setNote("Copied"));

  return (
    <div class="rt-editor">
      <div class="rt-list-head">
        <button class="sh-icon-btn" title="Back" onClick={onDone}>
          <Icon name="chevronLeft" size={18} />
        </button>
        <span>{saved ? saved.name : "New routine"}</span>
        {/* as wide as the Back button, so the title is in the middle */}
        <div style={{ width: 30, flex: "none" }} />
      </div>
      {err && <div class="cv-error">{err}</div>}
      <label class="rt-label">Name</label>
      <input class="rt-input" value={name} placeholder="Morning brief" onInput={(e) => setName((e.target as HTMLInputElement).value)} />
      <label class="rt-label">Instruction</label>
      <textarea
        class="rt-input"
        rows={5}
        value={instruction}
        placeholder="Look at the open pull requests and summarise what needs me today."
        onInput={(e) => setInstruction((e.target as HTMLTextAreaElement).value)}
      />
      <label class="rt-label">When</label>
      <div class="rt-seg">
        <button type="button" class={trigger === "schedule" ? "on" : ""} onClick={() => pickTrigger("schedule")}>
          <Icon name="clock" size={14} /> Schedule
        </button>
        <button type="button" class={trigger === "webhook" ? "on" : ""} onClick={() => pickTrigger("webhook")}>
          <Icon name="plug" size={14} /> Webhook
        </button>
        <button type="button" class={trigger === "plugin" ? "on" : ""} onClick={() => pickTrigger("plugin")}>
          <Icon name="bell" size={14} /> Plugin
        </button>
      </div>
      {trigger === "schedule" ? (
        <SchedulePicker value={schedule} onChange={setSchedule} />
      ) : trigger === "plugin" ? (
        <PluginTrigger
          plugins={plugins}
          pluginId={pluginId}
          onPlugin={pickPlugin}
          eventType={eventType}
          onEventType={setEventType}
          filters={filters}
          onFilters={setFilters}
          batch={batch}
          onBatch={setBatch}
        />
      ) : (
        <div class="rt-hook">
          {saved?.trigger === "webhook" && hookURL ? (
            <>
              <div class="rt-hint">POST JSON to this URL, signed with the secret (header X-Hub-Signature-256: sha256=HMAC of the body), or with Authorization: Bearer &lt;secret&gt;.</div>
              <div class="rt-copy">
                <code>{hookURL}</code>
                <button class="sh-icon-btn" title="Copy" onClick={() => copy(hookURL)}>
                  <Icon name="copy" size={15} />
                </button>
              </div>
              {secret ? (
                <div class="rt-copy secret">
                  <code>{secret}</code>
                  <button class="sh-icon-btn" title="Copy" onClick={() => copy(secret)}>
                    <Icon name="copy" size={15} />
                  </button>
                </div>
              ) : null}
              <div class="rt-hint">
                {secret ? "Copy the secret now: it is shown only once. " : "The secret was shown once when it was made. "}
                <button
                  type="button"
                  class="rt-link"
                  onClick={async () => {
                    if (!secret && !(await confirmDialog({ title: "Make a new secret?", message: "The old one stops working right away.", confirmLabel: "New secret", danger: true }))) return;
                    setErr("");
                    try {
                      const r = await api.rotateSecret(saved.id);
                      setSecret(r.secret ?? "");
                    } catch (e) {
                      setErr((e as Error).message);
                    }
                  }}
                >
                  New secret
                </button>
              </div>
            </>
          ) : (
            <div class="rt-hint">Save the routine to get its URL and secret.</div>
          )}
          <label class="rt-label">Event type (optional)</label>
          <input class="rt-input" value={eventType} placeholder="push, deployment.created, …" onInput={(e) => setEventType((e.target as HTMLInputElement).value)} />
          <div class="rt-hint">Taken from the X-GitHub-Event / X-Event-Type header or the body's type, event or action field. Empty: any.</div>
          <FiltersEditor filters={filters} onChange={setFilters} pathPlaceholder="ref" valuePlaceholder="refs/heads/main" />
        </div>
      )}
      {forAgent && (
        <>
          <div class="checkbox" style={{ marginTop: 12 }}>
            <input id="rt-fresh" type="checkbox" checked={fresh} onChange={(e) => setFresh((e.target as HTMLInputElement).checked)} />
            <label for="rt-fresh" style="margin:0;color:inherit">
              Start each run in a fresh conversation
            </label>
          </div>
          <div class="rt-hint">
            The agent then remembers nothing of what came before, except its memories and files, and a run costs fewer tokens. What you write later
            continues in the new conversation. The chat keeps its messages.
          </div>
        </>
      )}
      <div class="rt-actions">
        <button class="sh-btn primary small" disabled={busy || !name.trim() || !instruction.trim() || (trigger === "plugin" && !pluginId)} onClick={save}>
          {saved ? "Save" : "Create"}
        </button>
        {saved && (
          <button
            class="sh-btn small"
            onClick={async () => {
              try {
                await api.runRoutine(saved.id);
                setNote("Started a test run");
                loadRuns(saved.id);
              } catch (e) {
                setErr((e as Error).message);
              }
            }}
          >
            <Icon name="play" size={13} /> Run now
          </button>
        )}
        <span style={{ flex: 1 }} />
        {note && <span class="rt-note">{note}</span>}
        {saved && (
          <button
            class="sh-btn small"
            onClick={async () => {
              if (!(await confirmDialog({ title: `Delete the routine ${saved.name}?`, confirmLabel: "Delete routine", danger: true }))) return;
              setErr("");
              try {
                await api.deleteRoutine(saved.id);
                onDone();
              } catch (e) {
                setErr((e as Error).message);
              }
            }}
          >
            Delete
          </button>
        )}
      </div>
      {saved && (
        <>
          <label class="rt-label">Runs</label>
          {runs.length === 0 && <div class="rt-hint">No runs yet.</div>}
          {runs.map((run) => (
            <div class="rt-run">
              <RunBadge run={run} />
              <span class="t">{shortTime(run.scheduled_for ?? run.started_at)}</span>
              <span class="src">{run.source === "test" ? "test" : run.source}</span>
              {run.error && (
                <span class="err" title={run.error}>
                  {run.error}
                </span>
              )}
            </div>
          ))}
        </>
      )}
    </div>
  );
}

// ---- the Routines page ----

function startOfWeek(d: Date): Date {
  const s = new Date(d.getFullYear(), d.getMonth(), d.getDate());
  s.setDate(s.getDate() - ((s.getDay() + 6) % 7)); // Monday
  return s;
}

export function RoutinesPage({ sessions, chats }: { sessions: Session[]; chats: Chat[] }) {
  const [week, setWeek] = useState(() => startOfWeek(new Date()));
  const [routines, setRoutines] = useState<Routine[] | null>(null);
  const [entries, setEntries] = useState<CalendarEntry[]>([]);
  const [editing, setEditing] = useState<{ routine: Routine | null; target: { session_id?: string; chat_id?: string } } | null>(null);
  const [picking, setPicking] = useState(false);
  const [err, setErr] = useState("");
  const end = useMemo(() => new Date(week.getTime() + 7 * 86400000), [week]);
  const load = () => {
    setErr("");
    const failed = (e: unknown) => setErr((e as Error).message);
    api.routines().then((r) => setRoutines(r.routines)).catch(failed);
    api.routineCalendar(week, end).then((r) => setEntries(r.entries)).catch(failed);
  };
  useEffect(load, [week]);
  // The "New routine" menu closes on Escape and on a click beside it.
  const menu = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!picking) return;
    const away = (e: MouseEvent) => {
      if (!menu.current?.contains(e.target as Node)) setPicking(false);
    };
    const key = (e: KeyboardEvent) => e.key === "Escape" && setPicking(false);
    addEventListener("mousedown", away);
    addEventListener("keydown", key);
    return () => {
      removeEventListener("mousedown", away);
      removeEventListener("keydown", key);
    };
  }, [picking]);
  const byId = useMemo(() => new Map((routines ?? []).map((r) => [r.id, r])), [routines]);
  // All routines by their agent or chat, each under one heading, in the
  // order the targets first come in the list.
  const byTarget = useMemo(() => {
    const groups = new Map<string, Routine[]>();
    for (const r of routines ?? []) {
      const key = r.session_id ? `agent ${r.session_id}` : `chat ${r.chat_id}`;
      const group = groups.get(key);
      if (group) group.push(r);
      else groups.set(key, [r]);
    }
    return [...groups.values()];
  }, [routines]);
  const targetName = (r: Routine) => (r.session_id ? sessions.find((s) => s.id === r.session_id)?.name : chats.find((c) => c.id === r.chat_id)?.name) ?? "?";
  const days = Array.from({ length: 7 }, (_, i) => new Date(week.getTime() + i * 86400000));
  const today = new Date().toDateString();
  const upcoming = entries.filter((e) => !e.run && new Date(e.at) > new Date()).sort((a, b) => a.at.localeCompare(b.at)).slice(0, 8);
  const agentTargets = sessions.filter((s) => s.interface === "conversation");
  // With projects the targets come by project (agents, then chats); without,
  // one group without a heading, as before.
  const projects = useProjects();
  const targetGroups: { name: string | null; agents: Session[]; chats: Chat[] }[] = [{ name: null, agents: agentTargets, chats }];
  if (projects?.length) {
    const agentGroups = groupByProject(agentTargets, projects);
    const chatGroups = groupByProject(chats, projects);
    targetGroups.splice(0, 1);
    for (const p of [...projects, null]) {
      const agents = agentGroups.find((g) => g.project?.id === p?.id)?.items ?? [];
      const inChats = chatGroups.find((g) => g.project?.id === p?.id)?.items ?? [];
      if (agents.length + inChats.length > 0) targetGroups.push({ name: p ? projectLabel(p, projects) : "No project", agents, chats: inChats });
    }
  }

  if (editing)
    return (
      <div class="rt-page">
        <div class="rt-page-editor">
          <RoutineEditor
            routine={editing.routine}
            target={editing.target}
            onDone={() => {
              setEditing(null);
              load();
            }}
          />
        </div>
      </div>
    );

  return (
    <div class="rt-page">
      <div class="rt-page-head">
        <h2>Routines</h2>
        <span style={{ flex: 1 }} />
        <span class="rt-hint">Times in {localTZ}</span>
        <div class="sh-menu-wrap" ref={menu}>
          <button class="sh-btn small primary" aria-haspopup="menu" aria-expanded={picking} onClick={() => setPicking((p) => !p)}>
            <Icon name="plus" size={14} /> New routine
          </button>
          {picking && (
            <div class="sh-menu sh-target-menu" role="menu">
              <div class="sh-menu-scroll">
              {targetGroups.map((g, i) => (
                <>
                  {g.name !== null && <div class={`sh-menu-group ${i ? "next" : ""}`}>{g.name}</div>}
                  {g.agents.map((s) => (
                    <button
                      onClick={() => {
                        setPicking(false);
                        setEditing({ routine: null, target: { session_id: s.id } });
                      }}
                    >
                      <Avatar id={s.id} size={18} /> <span class="sh-model-name">{s.name}</span>
                    </button>
                  ))}
                  {g.name === null && g.agents.length > 0 && g.chats.length > 0 && <hr />}
                  {g.chats.map((c) => (
                    <button
                      onClick={() => {
                        setPicking(false);
                        setEditing({ routine: null, target: { chat_id: c.id } });
                      }}
                    >
                      <Icon name="chats" size={16} /> <span class="sh-model-name">{c.name}</span>
                    </button>
                  ))}
                </>
              ))}
              {agentTargets.length === 0 && chats.length === 0 && <div class="rt-hint" style={{ padding: 8 }}>Create an agent first.</div>}
              </div>
            </div>
          )}
        </div>
      </div>
      {err && <div class="cv-error">{err}</div>}
      <div class="rt-week-nav">
        <button class="sh-icon-btn" title="Previous week" onClick={() => setWeek(new Date(week.getTime() - 7 * 86400000))}>
          <Icon name="chevronLeft" size={17} />
        </button>
        <button class="sh-btn small" onClick={() => setWeek(startOfWeek(new Date()))}>
          Today
        </button>
        <button class="sh-icon-btn" title="Next week" onClick={() => setWeek(new Date(week.getTime() + 7 * 86400000))}>
          <Icon name="chevronRight" size={17} />
        </button>
        <b>
          {week.toLocaleDateString([], { month: "short", day: "numeric" })} – {new Date(end.getTime() - 86400000).toLocaleDateString([], { month: "short", day: "numeric", year: "numeric" })}
        </b>
      </div>
      <div class="rt-cal">
        <div class="rt-days-grid">
          {days.map((d) => {
            const list = entries.filter((e) => new Date(e.at).toDateString() === d.toDateString()).sort((a, b) => a.at.localeCompare(b.at));
            return (
              <div class={`rt-day ${d.toDateString() === today ? "today" : ""}`}>
                <div class="rt-day-head">
                  {d.toLocaleDateString([], { weekday: "short" })} <b>{d.getDate()}</b>
                </div>
                {list.slice(0, 6).map((e) => {
                  const r = byId.get(e.routine_id);
                  const st = e.run?.status;
                  return (
                    <button class={`rt-slot ${st === "failed" ? "bad" : ""}`} onClick={() => r && setEditing({ routine: r, target: {} })}>
                      <span class="time">
                        {st ? <Icon name={st === "failed" ? "x" : "check"} size={11} /> : <span class="dot" />}
                        {new Date(e.at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}
                      </span>
                      <span class="name">{r?.name ?? "deleted"}</span>
                      {r?.session_id && <Avatar id={r.session_id} size={16} />}
                    </button>
                  );
                })}
                {list.length > 6 && <div class="rt-more">+{list.length - 6} more</div>}
              </div>
            );
          })}
        </div>
        <div class="rt-upcoming">
          <div class="rt-label" style={{ marginTop: 0 }}>
            Upcoming runs
          </div>
          {upcoming.length === 0 && <div class="rt-hint">Nothing scheduled this week.</div>}
          {upcoming.map((e) => {
            const r = byId.get(e.routine_id);
            const sub = `${new Date(e.at).toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" })} · ${r ? targetName(r) : ""}`;
            return (
              <div class="rt-up">
                <span class="dot" />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div class="rt-row-name" title={r?.name}>
                    {r?.name}
                  </div>
                  <div class="rt-row-sub" title={sub}>
                    {sub}
                  </div>
                </div>
                {r?.session_id && <Avatar id={r.session_id} size={22} />}
              </div>
            );
          })}
        </div>
      </div>
      <div class="rt-all">
        <div class="rt-label">All routines</div>
        {routines === null && !err && <div class="rt-hint">Loading…</div>}
        {routines?.length === 0 && <div class="rt-hint">No routines yet.</div>}
        {byTarget.map((group) => {
          const first = group[0];
          return (
            <div class="rt-all-row">
              <span class="rt-target">
                {first.session_id ? <Avatar id={first.session_id} size={20} /> : <Icon name="chats" size={16} />}
                <Link href={first.session_id ? `/sessions/${first.session_id}` : `/chats/${first.chat_id}`}>{targetName(first)}</Link>
              </span>
              {group.map((r) => (
                <RoutineRow r={r} onOpen={() => setEditing({ routine: r, target: {} })} onChanged={load} onError={setErr} />
              ))}
            </div>
          );
        })}
      </div>
    </div>
  );
}
