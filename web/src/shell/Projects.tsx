// The project overview: one card per project, with its agents, who needs
// the owner, what each said last and how long it has been quiet. A page of
// its own (/projects), since / on a phone shows only the sidebar.
import type { Chat, Project, Session } from "../api";
import { Link } from "../router";
import { newProjectPrompt, projectLabel } from "../projects";
import { Avatar } from "./Avatar";
import { Icon } from "./icons";
import { agentLine, agentStatus, lastActive, needsYou } from "./format";

/** "5 min", "3 h", "2 d": how long ago, roughly. */
export function quietFor(iso: string): string {
  const ms = Date.now() - new Date(iso).getTime();
  if (!(ms >= 0)) return "";
  const min = Math.floor(ms / 60000);
  if (min < 1) return "just now";
  if (min < 60) return `${min} min`;
  const h = Math.floor(min / 60);
  if (h < 48) return `${h} h`;
  return `${Math.floor(h / 24)} d`;
}

export function ProjectsPage({ sessions, chats, projects }: { sessions: Session[] | null; chats: Chat[]; projects: Project[] | null }) {
  if (!sessions || !projects) return <div class="sh-placeholder">Loading…</div>;
  const known = new Set(projects.map((p) => p.id));
  const of = (id: string | null) => (id && known.has(id) ? id : "");
  const cards = [...projects, null]
    .map((p) => ({
      project: p,
      agents: sessions.filter((s) => of(s.project_id) === (p?.id ?? "")).sort((a, b) => lastActive(b).localeCompare(lastActive(a))),
      chats: chats.filter((c) => of(c.project_id) === (p?.id ?? "")).length,
    }))
    .filter((c) => c.project || c.agents.length > 0);
  return (
    <div class="rt-page pj-page">
      <div class="rt-page-head">
        <h2>Projects</h2>
        <span style={{ flex: 1 }} />
        <button class="sh-btn small primary" onClick={() => newProjectPrompt()}>
          <Icon name="plus" size={14} /> New project
        </button>
      </div>
      {projects.length === 0 && (
        <div class="rt-hint">No projects yet. A project groups agents and chats in the sidebar; pick one when you create an agent, or make one here.</div>
      )}
      <div class="pj-grid">
        {cards.map(({ project, agents, chats: nChats }) => {
          const waiting = agents.filter(needsYou);
          return (
            <section class="pj-card">
              <div class="pj-card-head">
                <Icon name="folder" size={16} />
                <b class="pj-name">{project ? projectLabel(project, projects) : "No project"}</b>
                {waiting.length > 0 && <span class="pj-needs">{waiting.length} need you</span>}
              </div>
              <div class="pj-meta">
                {agents.length} {agents.length === 1 ? "agent" : "agents"} · {nChats} {nChats === 1 ? "chat" : "chats"}
              </div>
              {agents.length === 0 && (
                <div class="rt-hint" style={{ padding: "6px 0" }}>
                  No agents yet. {project && <Link href={`/new?project=${project.id}`}>New agent</Link>}
                </div>
              )}
              {agents.map((s) => {
                const status = agentStatus(s);
                const busy = status === "working";
                return (
                  <Link href={`/sessions/${s.id}`} class={`pj-agent ${needsYou(s) ? "needs" : ""}`}>
                    <Avatar id={s.id} size={28} status={status} />
                    <span class="pj-agent-body">
                      <span class="pj-agent-top">
                        <span class="pj-agent-name">{s.name}</span>
                        <span class="pj-agent-state">{busy ? "working" : s.state === "running" ? `quiet ${quietFor(lastActive(s))}` : s.state}</span>
                      </span>
                      <span class="pj-agent-line">{agentLine(s)}</span>
                    </span>
                  </Link>
                );
              })}
            </section>
          );
        })}
      </div>
    </div>
  );
}
