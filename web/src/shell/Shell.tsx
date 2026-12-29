// The workspace, laid out like OpenBot: an icon rail, a sidebar of agents
// and chats, and the open conversation with its tabs.
import { Fragment } from "preact";
import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { api, subscribeChats, subscribeProjects, subscribeSessions, type Chat, type Project, type Session, type User } from "../api";
import { MAX_PROJECT_DEPTH, moveTargets, newProjectPrompt, projectLabel, projectTree, useProjects } from "../projects";
import { confirmDialog, errorDialog, promptDialog } from "../dialog";
import { Link, navigate, type Route } from "../router";
import { applyTheme, currentTheme } from "../theme";
import { Chats } from "../pages/Chats";
import { NewSession } from "../pages/NewSession";
import { Account } from "../pages/Account";
import { Avatar } from "./Avatar";
import { Icon } from "./icons";
import { AgentChat } from "./AgentChat";
import { RoutinesPage } from "./Routines";
import { ProjectsPage } from "./Projects";
import { agentLine, agentStatus, families, lastActive, needsYou, roleTag, shortTime } from "./format";
import "./shell.css";

const TABS_KEY = "agents-operator.tabs";

function loadTabs(): string[] {
  try {
    const v = JSON.parse(localStorage.getItem(TABS_KEY) || "[]");
    return Array.isArray(v) ? v.filter((x) => typeof x === "string").slice(0, 12) : [];
  } catch {
    return [];
  }
}

function saveTabs(tabs: string[]) {
  try {
    localStorage.setItem(TABS_KEY, JSON.stringify(tabs));
  } catch {
    /* private mode */
  }
}

// Collapsed sidebar sections, by key ("agents", "chats"; any other string
// works too). Only collapsed keys are stored. "Needs you" is never stored:
// it always starts open, so a question is not hidden by an old click.
const COLLAPSED_KEY = "agents-operator.collapsed";
const NOT_REMEMBERED = ["needs"];

function loadCollapsed(): Record<string, boolean> {
  try {
    const v = JSON.parse(localStorage.getItem(COLLAPSED_KEY) || "{}");
    if (!v || typeof v !== "object" || Array.isArray(v)) return {};
    return Object.fromEntries(
      Object.entries(v as Record<string, unknown>)
        .filter(([k, x]) => x === true && !NOT_REMEMBERED.includes(k))
        .map(([k]) => [k, true]),
    );
  } catch {
    return {};
  }
}

function saveCollapsed(c: Record<string, boolean>) {
  try {
    const keys = Object.keys(c).filter((k) => c[k] && !NOT_REMEMBERED.includes(k));
    localStorage.setItem(COLLAPSED_KEY, JSON.stringify(Object.fromEntries(keys.slice(-100).map((k) => [k, true]))));
  } catch {
    /* private mode */
  }
}

export function Shell(props: { user: User; route: Route; onLogout: () => void }) {
  const { route } = props;
  const [sessions, setSessions] = useState<Session[] | null>(null);
  const [chats, setChats] = useState<Chat[] | null>(null);
  const [error, setError] = useState("");
  const [search, setSearch] = useState("");
  const [tabs, setTabs] = useState<string[]>(loadTabs);
  const [theme, setTheme] = useState(currentTheme());
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>(loadCollapsed);

  const load = () => {
    api
      .sessions()
      .then((r) => setSessions(r.sessions))
      .catch((e) => setError((e as Error).message));
    api
      .chats()
      .then((r) => setChats(r.chats))
      .catch(() => setChats([]));
  };

  useEffect(() => {
    load();
    const stopS = subscribeSessions(
      (type, id, s) =>
        setSessions((cur) => {
          if (!cur) return cur;
          if (type === "deleted" || !s) return cur.filter((x) => x.id !== id);
          return cur.some((x) => x.id === id) ? cur.map((x) => (x.id === id ? s : x)) : [s, ...cur];
        }),
      load,
    );
    const stopC = subscribeChats(
      (id, chat) =>
        setChats((cur) => {
          if (!cur) return cur;
          if (!chat) return cur.filter((c) => c.id !== id);
          return cur.some((c) => c.id === id) ? cur.map((c) => (c.id === id ? chat : c)) : [...cur, chat];
        }),
      (msg) =>
        setChats(
          (cur) =>
            cur &&
            cur.map((c) => {
              if (c.id !== msg.chat_id) return c;
              const isNew = !c.last_message || msg.id > c.last_message.id;
              const open = location.pathname === `/chats/${c.id}`;
              return { ...c, last_message: isNew ? msg : c.last_message, unread: isNew && msg.author.kind === "session" && !open ? c.unread + 1 : c.unread };
            }),
        ),
    );
    // A dissolved project: the hub moved what was in it up a level without an
    // event per agent or chat.
    const stopP = subscribeProjects((id, p, movedTo) => {
      if (p) return;
      setSessions((cur) => cur && cur.map((s) => (s.project_id === id ? { ...s, project_id: movedTo } : s)));
      setChats((cur) => cur && cur.map((c) => (c.project_id === id ? { ...c, project_id: movedTo } : c)));
    });
    const onTheme = (e: Event) => setTheme((e as CustomEvent).detail);
    addEventListener("agents-operator:theme", onTheme);
    return () => {
      stopS();
      stopC();
      stopP();
      removeEventListener("agents-operator:theme", onTheme);
    };
  }, []);

  // Opening a conversation opens its tab.
  const path = route.path === "/sessions/:id" ? `/sessions/${route.params.id}` : route.path === "/chats/:id" ? `/chats/${route.params.id}` : "";
  useEffect(() => {
    if (!path || route.params.id === "new") return;
    setTabs((cur) => {
      if (cur.includes(path)) return cur;
      const next = [...cur, path].slice(-12);
      saveTabs(next);
      return next;
    });
  }, [path]);

  const closeTab = (p: string) => {
    setTabs((cur) => {
      const i = cur.indexOf(p);
      const next = cur.filter((x) => x !== p);
      saveTabs(next);
      if (p === path) navigate(next[Math.min(i, next.length - 1)] ?? "/");
      return next;
    });
  };

  const q = search.trim().toLowerCase();
  const agents = useMemo(() => {
    const list = (sessions ?? []).filter((s) => !q || `${s.name} ${s.handle} ${s.agent} ${s.persona}`.toLowerCase().includes(q));
    return list.sort((a, b) => lastActive(b).localeCompare(lastActive(a)));
  }, [sessions, q]);
  // "Needs you" and the rail's dot ignore the search: a question from an
  // agent the filter hides must not disappear with it.
  const attention = useMemo(() => (sessions ?? []).filter(needsYou).sort((a, b) => lastActive(b).localeCompare(lastActive(a))), [sessions]);
  const chatList = useMemo(() => {
    const list = (chats ?? []).filter((c) => !q || `${c.name} ${c.description}`.toLowerCase().includes(q));
    return list.sort((a, b) => (b.last_message?.created_at ?? b.created_at).localeCompare(a.last_message?.created_at ?? a.created_at));
  }, [chats, q]);
  const unreadChats = (chats ?? []).reduce((n, c) => n + (c.unread > 0 ? 1 : 0), 0);

  const current = route.path === "/sessions/:id" ? sessions?.find((s) => s.id === route.params.id) : undefined;
  // What is on screen is read: when it is opened, when its agent finishes
  // meanwhile, and when the tab comes back to the front.
  const [visible, setVisible] = useState(!document.hidden);
  useEffect(() => {
    const onVisible = () => setVisible(!document.hidden);
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);
  const seenId = visible && current?.unread ? current.id : "";
  useEffect(() => {
    if (!seenId) return;
    api
      .markSessionRead(seenId)
      .then((r) => setSessions((cur) => cur && cur.map((s) => (s.id === r.id ? { ...s, unread: r.unread } : s))))
      .catch(() => undefined); // it stays unread; opening it again retries
  }, [seenId]);
  const unreadAgents = (sessions ?? []).some((s) => s.unread && s.id !== seenId);
  const currentChat = route.path === "/chats/:id" ? chats?.find((c) => c.id === route.params.id) : undefined;
  const open = Boolean(path) || ["/chats", "/routines", "/projects", "/new", "/sessions/:id/edit", "/account"].includes(route.path);
  const setSection = (k: string, closed: boolean) =>
    setCollapsed((c) => {
      if (Boolean(c[k]) === closed) return c;
      const next = { ...c, [k]: closed };
      saveCollapsed(next);
      return next;
    });
  const toggle = (k: string) => setSection(k, !collapsed[k]);

  // Projects: one section each, then the agents and chats without one.
  // Without projects the sidebar is "Agents" and "Chats" as before.
  const projects = useProjects();
  const [menu, setMenu] = useState<{ project: Project; anchor: HTMLElement } | null>(null);
  const sections = useMemo(
    () => (projects?.length ? projectSections(projects, sessions ?? [], chats ?? [], agents, chatList, q, seenId) : null),
    [projects, sessions, chats, agents, chatList, q, seenId],
  );
  // The project of what is open expands, and the ones around it.
  const activeKey = current ? sectionKey(current.project_id, projects) : currentChat ? sectionKey(currentChat.project_id, projects) : "";
  useEffect(() => {
    if (!sections || !activeKey) return;
    setSection(activeKey, false);
    sections.find((s) => s.key === activeKey)?.above.forEach((k) => setSection(k, false));
  }, [activeKey, Boolean(sections)]);
  // With a project inside another the list is a folder tree with smaller
  // rows; without one it is plain sections.
  const foldered = Boolean(projects?.some((p) => projects.some((o) => o.id === p.parent_id)));
  const size = foldered ? 30 : 40;
  const agentBlocks = (list: Session[]) =>
    families(list).map((f) =>
      f.length === 1 ? (
        <AgentRow key={f[0].id} s={f[0]} seen={f[0].id === seenId} active={f[0].id === current?.id} size={size} />
      ) : (
        <div key={f[0].origin_id || f[0].id} class="sh-family">
          {f.map((s) => (
            <AgentRow key={s.id} s={s} seen={s.id === seenId} active={s.id === current?.id} size={size} />
          ))}
        </div>
      ),
    );
  const sectionList = (list: Section[]): preact.ComponentChildren =>
    list.map((sec) => {
      const closed = !q && Boolean(collapsed[sec.key]);
      const inside = foldered ? (sections ?? []).filter((x) => x.above.at(-1) === sec.key) : [];
      const hint = sec.project && sec.total === 0 && !sec.nested;
      const body = !closed && (
        <>
          {agentBlocks(sec.agents)}
          {sec.agents.length > 0 && sec.chats.length > 0 && <div class="sh-divider" />}
          {sec.chats.map((c) => (
            <ChatRow key={c.id} c={c} active={c.id === currentChat?.id} size={size} />
          ))}
          {hint && (
            <div class="sh-empty-list">
              Nothing here yet. <Link href={`/new?project=${sec.project!.id}`}>New agent</Link>
            </div>
          )}
          {sectionList(inside)}
        </>
      );
      return (
        <Fragment key={sec.key}>
          <ProjectHead sec={sec} closed={closed} foldered={foldered} onToggle={() => toggle(sec.key)} onMenu={(anchor) => setMenu({ project: sec.project!, anchor })} />
          {foldered ? body && <div class="sh-tree-inside">{body}</div> : body}
        </Fragment>
      );
    });

  let content: preact.ComponentChildren;
  if (route.path === "/sessions/:id") {
    if (!sessions) content = <div class="sh-placeholder">Loading…</div>;
    else if (!current)
      content = (
        <div class="sh-placeholder">
          <h2>Not found</h2>This agent does not exist (any more).
        </div>
      );
    else if (current.interface === "conversation") content = <AgentChat key={current.id} session={current} />;
    else content = <TerminalSession session={current} />;
  } else if (route.path === "/new") {
    content = (
      <div class="sh-form">
        <NewSession key={location.search} user={props.user} onLogout={props.onLogout} embedded />
      </div>
    );
  } else if (route.path === "/sessions/:id/edit") {
    content = (
      <div class="sh-form">
        <NewSession key={route.params.id} user={props.user} onLogout={props.onLogout} embedded edit={route.params.id} />
      </div>
    );
  } else if (route.path === "/account") {
    content = (
      <div class="sh-form">
        <Account user={props.user} onLogout={props.onLogout} embedded />
      </div>
    );
  } else if (route.path === "/routines") {
    content = <RoutinesPage sessions={sessions ?? []} chats={chats ?? []} />;
  } else if (route.path === "/projects") {
    content = <ProjectsPage sessions={sessions} chats={chats ?? []} projects={projects} />;
  } else if (route.path === "/chats/:id" || route.path === "/chats") {
    content = <Chats key={(route.params.id ?? "list") + location.search} user={props.user} onLogout={props.onLogout} chatId={route.params.id === "new" ? undefined : route.params.id} embedded creating={route.params.id === "new"} />;
  } else {
    content = (
      <div class="sh-placeholder">
        <Icon name="bot" size={34} />
        <h2>Your agents</h2>
        Pick an agent or a chat on the left, or start a new agent. Every agent keeps its own workspace and conversation.
        <div style={{ marginTop: 16, display: "flex", gap: 8, justifyContent: "center" }}>
          <Link href="/new" class="sh-btn primary">
            <Icon name="plus" size={16} /> New agent
          </Link>
          <Link href="/chats/new" class="sh-btn">
            <Icon name="chats" size={16} /> New chat
          </Link>
        </div>
      </div>
    );
  }

  return (
    <div class={`sh ${open ? "sh-open" : ""}`}>
      <nav class="sh-rail">
        <Link href="/" class="logo" title="agents-operator">
          ao
        </Link>
        <Link href="/" class={`sh-rail-btn ${!route.path.startsWith("/chats") && route.path !== "/routines" && route.path !== "/projects" ? "active" : ""}`} title="Agents">
          <Icon name="bot" size={20} />
          {(attention.length > 0 || unreadAgents) && <span class="dot" />}
        </Link>
        <Link href={chatList[0] ? `/chats/${chatList[0].id}` : "/chats/new"} class={`sh-rail-btn ${route.path.startsWith("/chats") ? "active" : ""}`} title="Chats">
          <Icon name="chats" size={20} />
          {unreadChats > 0 && <span class="dot" />}
        </Link>
        <Link href="/routines" class={`sh-rail-btn ${route.path === "/routines" ? "active" : ""}`} title="Routines">
          <Icon name="clock" size={20} />
        </Link>
        {projects?.length ? (
          <Link href="/projects" class={`sh-rail-btn ${route.path === "/projects" ? "active" : ""}`} title="Projects">
            <Icon name="folder" size={20} />
          </Link>
        ) : null}
        <Link href="/new" class="sh-rail-btn" title="New agent">
          <Icon name="plus" size={20} />
        </Link>
        <span class="spacer" />
        <button class="sh-rail-btn" title="Theme" onClick={() => applyTheme(theme === "dark" ? "light" : "dark")}>
          <Icon name={theme === "dark" ? "sun" : "moon"} size={19} />
        </button>
        <Link href="/account" class="sh-rail-btn" title={`Account (${props.user.username})`}>
          <Icon name="sliders" size={19} />
        </Link>
        <button class="sh-rail-btn" title="Log out" onClick={props.onLogout}>
          <Icon name="logout" size={19} />
        </button>
      </nav>

      <aside class="sh-side">
        <div class="sh-side-head">
          <span class="title">Agents</span>
          <Link href="/chats/new" class="sh-icon-btn" title="New chat">
            <Icon name="chats" size={17} />
          </Link>
          <Link href="/new" class="sh-icon-btn" title="New agent">
            <Icon name="plus" size={18} />
          </Link>
        </div>
        <label class="sh-search">
          <Icon name="search" size={16} />
          <input placeholder="Search" value={search} onInput={(e) => setSearch((e.target as HTMLInputElement).value)} />
          {search && (
            <button class="sh-icon-btn" style={{ width: 22, height: 22 }} onClick={() => setSearch("")} title="Clear">
              <Icon name="x" size={14} />
            </button>
          )}
        </label>
        <div class="sh-list">
          {error && <div class="sh-empty-list">{error}</div>}
          {attention.length > 0 && (
            <>
              <button class="sh-section" onClick={() => toggle("needs")}>
                Needs you <span class="count">{attention.length}</span>
                <span class="grow" />
                <Icon name={collapsed.needs ? "chevronRight" : "chevronDown"} size={14} />
              </button>
              {!collapsed.needs &&
                attention.map((s) => <AgentRow s={s} seen={s.id === seenId} active={s.id === current?.id} tag={projects?.length ? (projects.find((p) => p.id === s.project_id)?.name ?? "No project") : undefined} />)}
            </>
          )}
          {sections ? (
            <>
              {foldered ? <div class="sh-tree">{sectionList(sections.filter((sec) => !sec.above.length))}</div> : sectionList(sections)}
              {q && sections.length === 0 && <div class="sh-empty-list">Nothing matches.</div>}
              {menu && <ProjectMenu {...menu} projects={projects ?? []} onClose={() => setMenu(null)} />}
            </>
          ) : (
            <>
              <button class="sh-section" onClick={() => toggle("agents")}>
                Agents
                <span class="grow" />
                <Icon name={collapsed.agents ? "chevronRight" : "chevronDown"} size={14} />
              </button>
              {!collapsed.agents && (
                <>
                  {sessions === null && <div class="sh-empty-list">Loading…</div>}
                  {sessions?.length === 0 && (
                    <div class="sh-empty-list">
                      No agents yet. <Link href="/new">Create one</Link>: it gets its own workspace, and you talk to it here.
                    </div>
                  )}
                  {agentBlocks(agents)}
                </>
              )}
              <button class="sh-section" onClick={() => toggle("chats")}>
                Chats
                <span class="grow" />
                <Icon name={collapsed.chats ? "chevronRight" : "chevronDown"} size={14} />
              </button>
              {!collapsed.chats && (
                <>
                  {chats?.length === 0 && (
                    <div class="sh-empty-list">
                      No chats yet. <Link href="/chats/new">Start one</Link> and add agents: they work together there.
                    </div>
                  )}
                  {chatList.map((c) => (
                    <ChatRow c={c} active={c.id === currentChat?.id} />
                  ))}
                </>
              )}
            </>
          )}
        </div>
        <div class="sh-side-foot">
          <button class="sh-icon-btn" title="Theme" onClick={() => applyTheme(theme === "dark" ? "light" : "dark")}>
            <Icon name={theme === "dark" ? "sun" : "moon"} size={18} />
          </button>
          <Link href="/account" class="sh-icon-btn" title="Account">
            <Icon name="sliders" size={18} />
          </Link>
          <Link href="/routines" class="sh-icon-btn" title="Routines">
            <Icon name="clock" size={18} />
          </Link>
          {projects?.length ? (
            <Link href="/projects" class="sh-icon-btn" title="Projects">
              <Icon name="folder" size={18} />
            </Link>
          ) : null}
          <span style={{ flex: 1 }} />
          <button class="sh-icon-btn" title="Log out" onClick={props.onLogout}>
            <Icon name="logout" size={18} />
          </button>
        </div>
      </aside>

      <main class="sh-main">
        <div class="sh-topbar">
          <Link href="/" class="sh-icon-btn sh-back" title="Back">
            <Icon name="chevronLeft" size={20} />
          </Link>
          <div class="sh-tabs">
            {tabs.map((t) => {
              const [, kind, id] = t.split("/");
              const s = kind === "sessions" ? sessions?.find((x) => x.id === id) : undefined;
              const c = kind === "chats" ? chats?.find((x) => x.id === id) : undefined;
              if (!s && !c) return null;
              return (
                <Link href={t} class={`sh-tab ${t === path ? "active" : ""}`}>
                  {s ? <Avatar id={s.id} size={18} /> : <Icon name="chats" size={16} />}
                  <span class="name">{s?.name ?? c?.name}</span>
                  <button
                    class="close"
                    title="Close tab"
                    onClick={(e) => {
                      e.preventDefault();
                      e.stopPropagation();
                      closeTab(t);
                    }}
                  >
                    <Icon name="x" size={13} />
                  </button>
                </Link>
              );
            })}
          </div>
          <div id="sh-topbar-slot" class="sh-slot" />
        </div>
        <div class="sh-content">{content}</div>
      </main>
    </div>
  );
}

/** One project's part of the sidebar ("No project" when project is null). */
interface Section {
  key: string;
  project: Project | null;
  /** What is shown: the search's matches, or all of it. */
  agents: Session[];
  chats: Chat[];
  /** The keys of the projects around it, outermost first, and whether there are any inside. */
  above: string[];
  nested: boolean;
  /** All of it and of the projects inside, whatever the search: for the collapsed header. */
  total: number;
  attention: boolean;
  unread: number;
}

/** The collapse key of a project's section; an unknown project counts as none. */
function sectionKey(projectId: string | null, projects: Project[] | null): string {
  return projectId && projects?.some((p) => p.id === projectId) ? `project:${projectId}` : "project:none";
}

/**
 * The sidebar's sections: each project by name, followed by the ones inside
 * it, then the agents and chats without one. shownAgents and shownChats are the sorted lists after the
 * search; a project whose name matches shows all that is in it. While
 * searching, sections without a match are left out (the projects around a
 * match stay, as headers); otherwise only an empty "No project" is.
 */
function projectSections(projects: Project[], sessions: Session[], chats: Chat[], shownAgents: Session[], shownChats: Chat[], q: string, seenId: string): Section[] {
  const known = new Set(projects.map((p) => p.id));
  const of = (id: string | null) => (id && known.has(id) ? id : "");
  const byActivity = (list: Session[]) => [...list].sort((a, b) => lastActive(b).localeCompare(lastActive(a)));
  const byMessage = (list: Chat[]) =>
    [...list].sort((a, b) => (b.last_message?.created_at ?? b.created_at).localeCompare(a.last_message?.created_at ?? a.created_at));
  const tree = projectTree(projects);
  const all: Section[] = [...tree, null].map((node) => {
    const project = node?.project ?? null;
    const id = project?.id ?? "";
    // The project and the ones inside it.
    const ids = new Set([id, ...tree.filter((n) => project && n.above.includes(project)).map((n) => n.project.id)]);
    const inAll = sessions.filter((s) => ids.has(of(s.project_id)));
    const chatsInAll = chats.filter((c) => ids.has(of(c.project_id)));
    const whole = Boolean(q && node && [...node.above, node.project].some((p) => p.name.toLowerCase().includes(q)));
    return {
      key: project ? `project:${project.id}` : "project:none",
      project,
      agents: whole ? byActivity(sessions.filter((s) => of(s.project_id) === id)) : shownAgents.filter((s) => of(s.project_id) === id),
      chats: whole ? byMessage(chats.filter((c) => of(c.project_id) === id)) : shownChats.filter((c) => of(c.project_id) === id),
      above: (node?.above ?? []).map((p) => `project:${p.id}`),
      nested: ids.size > 1,
      total: inAll.length + chatsInAll.length,
      attention: inAll.some(needsYou),
      unread: chatsInAll.filter((c) => c.unread > 0).length + inAll.filter((s) => s.unread && s.id !== seenId).length,
    };
  });
  if (!q) return all.filter((sec) => sec.project || sec.total > 0);
  const hits = all.filter((sec) => sec.agents.length + sec.chats.length > 0);
  return all.filter((sec) => hits.includes(sec) || hits.some((h) => h.above.includes(sec.key)));
}

/**
 * A project's header: a toggle (collapsed, it says how much is inside and
 * whether anything waits) and, for a real project, a "…" for its menu.
 * Section headers are buttons, so the "…" sits next to the toggle, not in it.
 */
function ProjectHead({ sec, closed, foldered, onToggle, onMenu }: { sec: Section; closed: boolean; foldered: boolean; onToggle: () => void; onMenu: (anchor: HTMLElement) => void }) {
  return (
    <div class="sh-project-row">
      <ProjectToggle sec={sec} closed={closed} foldered={foldered} onToggle={onToggle} />
      {sec.project && (
        <button
          class="sh-icon-btn sh-project-more"
          title={`${sec.project.name}: more`}
          aria-haspopup="menu"
          onClick={(e) => onMenu(e.currentTarget as HTMLElement)}
        >
          <Icon name="more" size={15} />
        </button>
      )}
    </div>
  );
}

/** In the folder tree the arrow and a folder come before the name, otherwise the arrow is at the end. */
function ProjectToggle({ sec, closed, foldered, onToggle }: { sec: Section; closed: boolean; foldered: boolean; onToggle: () => void }) {
  return (
    <button class="sh-section sh-project-head" onClick={onToggle} aria-expanded={!closed}>
      {foldered && (
        <>
          <Icon name={closed ? "chevronRight" : "chevronDown"} size={14} class="sh-tree-arrow" />
          <Icon name="folder" size={15} />
        </>
      )}
      <span class="name">{sec.project?.name ?? "No project"}</span>
      {closed && (
        <>
          <span class="sh-project-total" title={`${sec.total} agents and chats`}>
            {sec.total}
          </span>
          {sec.attention && <span class="sh-project-dot" title="An agent needs you" />}
          {sec.unread > 0 && (
            <span class="sh-unread" title="Agents and chats with something new">
              {sec.unread}
            </span>
          )}
        </>
      )}
      <span class="grow" />
      {!foldered && <Icon name={closed ? "chevronRight" : "chevronDown"} size={14} />}
    </button>
  );
}

/**
 * A project's menu. It is fixed over the list (inside the scrolling list it
 * would be cut off) and closes on Escape, a click elsewhere, or when its
 * button moves: the list or the page scrolls, or the window is resized.
 * Other scrolling (a conversation following its agent) leaves it open.
 */
function ProjectMenu({ project, projects, anchor, onClose }: { project: Project; projects: Project[]; anchor: HTMLElement; onClose: () => void }) {
  // "Move to…" turns the menu into the list of places.
  const [moving, setMoving] = useState(false);
  const targets = moveTargets(project, projects);
  const depth = projectTree(projects).find((n) => n.project.id === project.id)?.depth ?? 0;
  const parent = projects.find((p) => p.id === project.parent_id);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const away = (e: Event) => {
      if (!ref.current?.contains(e.target as Node)) onClose();
    };
    const key = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    const scrolled = (e: Event) => {
      const t = e.target;
      if (t === document || (t instanceof Node && t.contains(anchor))) onClose();
    };
    addEventListener("mousedown", away);
    addEventListener("keydown", key);
    addEventListener("scroll", scrolled, true);
    addEventListener("resize", onClose);
    return () => {
      removeEventListener("mousedown", away);
      removeEventListener("keydown", key);
      removeEventListener("scroll", scrolled, true);
      removeEventListener("resize", onClose);
    };
  }, []);
  const { right: x, bottom: y } = anchor.getBoundingClientRect();
  const go = (href: string) => {
    onClose();
    navigate(href);
  };
  const act = async (fn: () => Promise<unknown>) => {
    onClose();
    try {
      await fn();
    } catch (e) {
      errorDialog(e);
    }
  };
  // Below the button, its right edge on the button's, kept on the screen.
  const width = 220;
  const left = Math.max(8, Math.min(x - width, innerWidth - width - 8));
  const top = Math.min(y + 4, innerHeight - 260);
  if (moving)
    return (
      <div class="sh-menu sh-project-menu" role="menu" ref={ref} style={{ position: "fixed", left: `${left}px`, top: `${top}px`, right: "auto", width: `${width}px` }}>
        <div class="rt-hint" style={{ padding: "4px 10px 6px" }}>Move {project.name} to</div>
        <div class="sh-menu-scroll" style={{ maxHeight: "200px" }}>
          {[{ id: "", name: "Top level" }, ...targets.map((n) => ({ id: n.project.id, name: projectLabel(n.project, projects) }))].map((t) => {
            const here = (parent?.id ?? "") === t.id;
            return (
              <button disabled={here} title={t.name} onClick={() => act(() => api.moveProject(project.id, t.id))}>
                <span style={{ width: 16, flex: "none" }}>{here && <Icon name="check" size={14} />}</span>
                <span class="sh-model-name">{t.name}</span>
              </button>
            );
          })}
        </div>
      </div>
    );
  return (
    <div class="sh-menu sh-project-menu" role="menu" ref={ref} style={{ position: "fixed", left: `${left}px`, top: `${top}px`, right: "auto", width: `${width}px` }}>
      <button onClick={() => go(`/new?project=${project.id}`)}>
        <Icon name="plus" size={16} /> New agent here
      </button>
      <button onClick={() => go(`/chats/new?project=${project.id}`)}>
        <Icon name="chats" size={16} /> New chat here
      </button>
      {depth + 1 < MAX_PROJECT_DEPTH && (
        <button onClick={() => act(() => newProjectPrompt(project))}>
          <Icon name="folder" size={16} /> New project here
        </button>
      )}
      <button
        onClick={() =>
          act(async () => {
            const name = await promptDialog({ title: `Rename ${project.name}`, label: "Name", initial: project.name, confirmLabel: "Rename project", required: true });
            if (name?.trim() && name.trim() !== project.name) await api.renameProject(project.id, name.trim());
          })
        }
      >
        <Icon name="pencil" size={16} /> Rename
      </button>
      {(parent || targets.length > 0) && (
        <button onClick={() => setMoving(true)}>
          <Icon name="folder" size={16} /> Move to…
        </button>
      )}
      <hr />
      <button
        class="danger"
        onClick={() =>
          act(async () => {
            if (!(await confirmDialog({ title: `Dissolve ${project.name}?`, message: parent ? `What is in it moves to ${parent.name}.` : projects.some((p) => p.parent_id === project.id) ? "Its agents and chats stay, without a project. The projects in it move to the top level." : "Its agents and chats stay, without a project.", confirmLabel: "Dissolve project", danger: true }))) return;
            await api.deleteProject(project.id);
          })
        }
      >
        <Icon name="x" size={16} /> Dissolve project
      </button>
    </div>
  );
}

/** seen: it is on screen, so its unread dot is about to go. */
function AgentRow({ s, active, seen, tag, size = 40 }: { s: Session; active: boolean; seen: boolean; tag?: string; size?: number }) {
  const status = agentStatus(s);
  const line = agentLine(s);
  return (
    <Link href={`/sessions/${s.id}`} class={`sh-row ${active ? "active" : ""}`} title={`${s.name} (@${s.handle})`}>
      <Avatar id={s.id} size={size} status={status} />
      <div class="sh-row-body">
        <div class="sh-row-top">
          <span class="sh-row-name">{s.name}</span>
          <span class="sh-tag">{tag ?? roleTag(s)}</span>
          <span class="sh-row-time">{shortTime(lastActive(s))}</span>
        </div>
        <div class="sh-row-sub">
          <span class={`text ${status === "working" ? "working" : ""}`}>{line}</span>
          {s.unread && !seen && <span class="sh-unread-dot" title="Something new" />}
        </div>
      </div>
    </Link>
  );
}

function ChatRow({ c, active, size = 40 }: { c: Chat; active: boolean; size?: number }) {
  const m = c.last_message;
  const who = m ? (m.author.kind === "owner" ? "You" : m.author.name) : "";
  const text = m ? m.text.replace(/\s+/g, " ").trim() || (m.attachments.length ? "📎 file" : "") : "No messages yet";
  const members = c.members.slice(0, 3);
  return (
    <Link href={`/chats/${c.id}`} class={`sh-row ${active ? "active" : ""}`}>
      {members.length ? (
        <span class="sh-stack">
          {members.map((mb) => (
            <Avatar id={mb.session_id} size={members.length > 1 ? size * 0.7 : size} />
          ))}
        </span>
      ) : (
        <span class="sh-chat-icon">
          <Icon name="chats" size={18} />
        </span>
      )}
      <div class="sh-row-body">
        <div class="sh-row-top">
          <span class="sh-row-name">{c.name}</span>
          {c.muted && <span class="sh-tag">muted</span>}
          <span class="sh-row-time">{shortTime(m?.created_at ?? c.created_at)}</span>
        </div>
        <div class="sh-row-sub">
          <span class="text">{m ? `${who}: ${text}` : text}</span>
          {c.unread > 0 && <span class="sh-unread">{c.unread}</span>}
        </div>
      </div>
    </Link>
  );
}

/** A session still in terminal mode: open its terminal or switch it. */
function TerminalSession({ session }: { session: Session }) {
  const canConvert = session.agent !== "shell";
  return (
    <div class="sh-placeholder">
      <Avatar id={session.id} size={56} status={agentStatus(session)} />
      <h2>{session.name}</h2>
      {canConvert
        ? "This agent still runs in a terminal. Switch it to a conversation (in its settings, while it is stopped) to chat with it here."
        : "A shell session: it only has a terminal."}
      <div style={{ marginTop: 16, display: "flex", gap: 8, justifyContent: "center", flexWrap: "wrap" }}>
        <Link href={`/sessions/${session.id}/terminal`} class="sh-btn primary">
          <Icon name="terminal" size={16} /> Open terminal
        </Link>
        {canConvert && (
          <Link href={`/sessions/${session.id}/edit`} class="sh-btn">
            <Icon name="sliders" size={16} /> Settings
          </Link>
        )}
      </div>
    </div>
  );
}
