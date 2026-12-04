import { useEffect, useRef, useState } from "preact/hooks";
import type { Session } from "../api";
import { groupByProject, useProjects } from "../projects";

/**
 * Checkboxes for picking agents. With projects they come in groups, the
 * project `first` on top, each with a box for the whole group; with more
 * than a handful there is a search field. Without projects it is the plain
 * list it always was.
 */
export function AgentPicks(props: {
  sessions: Session[];
  value: string[];
  onChange: (ids: string[]) => void;
  /** The project to list first. */
  first?: string;
  /** The label of a group's box; it picks the group's agents shown right now. */
  allLabel?: (name: string) => string;
  row: (s: Session) => preact.ComponentChildren;
}) {
  const projects = useProjects();
  const [q, setQ] = useState("");
  const query = q.trim().toLowerCase();
  const shown = props.sessions.filter((s) => !query || `${s.name} ${s.handle} ${s.agent}`.toLowerCase().includes(query));
  const groups = projects?.length ? groupByProject(shown, projects, props.first) : [{ project: null, items: shown }];
  const set = (ids: string[], on: boolean) => props.onChange(on ? [...props.value, ...ids.filter((id) => !props.value.includes(id))] : props.value.filter((id) => !ids.includes(id)));
  return (
    <div class="member-picks">
      {props.sessions.length > 8 && (
        <input class="member-search" type="search" placeholder="Search agents" value={q} onInput={(e) => setQ((e.target as HTMLInputElement).value)} />
      )}
      {query && shown.length === 0 && <div class="muted">No agent matches.</div>}
      {groups.map((g) => (
        <>
          {projects?.length ? (
            <GroupBox
              label={(props.allLabel ?? ((n) => `${n} · all`))(g.project?.name ?? "No project")}
              ids={g.items.map((s) => s.id)}
              value={props.value}
              onChange={(on) => set(g.items.map((s) => s.id), on)}
            />
          ) : null}
          {g.items.map((s) => (
            <label class={`member-pick ${projects?.length ? "grouped" : ""}`}>
              <input type="checkbox" checked={props.value.includes(s.id)} onChange={(e) => set([s.id], (e.target as HTMLInputElement).checked)} />
              {props.row(s)}
            </label>
          ))}
        </>
      ))}
    </div>
  );
}

/** A group's header: ticked when all of it is picked, half when some are. */
function GroupBox(props: { label: string; ids: string[]; value: string[]; onChange: (on: boolean) => void }) {
  const ref = useRef<HTMLInputElement>(null);
  const n = props.ids.filter((id) => props.value.includes(id)).length;
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = n > 0 && n < props.ids.length;
  });
  return (
    <label class="member-pick member-group">
      <input ref={ref} type="checkbox" checked={n === props.ids.length} onChange={(e) => props.onChange((e.target as HTMLInputElement).checked)} />
      <span>{props.label}</span>
    </label>
  );
}
