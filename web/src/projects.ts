// The owner's projects, shared by every part of the page that needs them:
// one request, kept current by the event stream.
import { useEffect, useState } from "preact/hooks";
import { api, subscribeProjects, type Project } from "./api";
import { errorDialog, promptDialog } from "./dialog";

let projects: Project[] | null = null;
const listeners = new Set<(p: Project[] | null) => void>();
let stop: (() => void) | null = null;
// The cache belongs to whoever is signed in: it is dropped when the last
// user of it goes (the shell, at logout), and an answer for a request from
// before that (an older generation) is thrown away.
let generation = 1;
// The generation of the load that is running, 0 for none, and the events
// that arrived meanwhile: its answer may predate them.
let loading = 0;
let pending: [string, Project | null][] = [];

function set(next: Project[] | null) {
  projects = next && [...next].sort(byName);
  listeners.forEach((fn) => fn(projects));
}

/** list with one project event applied: created or renamed (p), or dissolved. */
function apply(list: Project[], id: string, p: Project | null): Project[] {
  if (!p) return list.filter((x) => x.id !== id);
  return list.some((x) => x.id === id) ? list.map((x) => (x.id === id ? p : x)) : [...list, p];
}

function load() {
  if (loading === generation) return;
  const gen = (loading = generation);
  pending = [];
  api
    .projects()
    .then((r) => {
      if (gen !== generation) return;
      set(pending.reduce((list, [id, p]) => apply(list, id, p), r.projects));
      pending = [];
    })
    .catch(() => {
      if (gen === generation && projects === null) set([]);
    })
    .finally(() => {
      if (loading === gen) loading = 0;
    });
}

function onEvent(id: string, p: Project | null) {
  if (loading === generation) pending.push([id, p]);
  if (projects) set(apply(projects, id, p));
}

/** Projects by name, as the sidebar lists them. */
export function byName(a: Project, b: Project): number {
  return a.name.localeCompare(b.name, undefined, { sensitivity: "base" }) || a.id.localeCompare(b.id);
}

/** The owner's projects by name (null until loaded), current with every change. */
export function useProjects(): Project[] | null {
  const [list, setList] = useState(projects);
  useEffect(() => {
    listeners.add(setList);
    if (!stop) stop = subscribeProjects(onEvent, load);
    if (projects === null) load();
    else setList(projects);
    return () => {
      listeners.delete(setList);
      if (listeners.size === 0) {
        stop?.();
        stop = null;
        projects = null;
        pending = [];
        loading = 0;
        generation++;
      }
    };
  }, []);
  return list;
}

/** A project the page made itself: shown at once, before its event arrives. */
export function addProject(p: Project) {
  if (projects && !projects.some((x) => x.id === p.id)) set([...projects, p]);
}

/**
 * Ask for a name and create a project; the new one, or null when the owner
 * cancelled. Errors are shown and give null.
 */
export async function newProjectPrompt(): Promise<Project | null> {
  const name = await promptDialog({ title: "New project", label: "Name", confirmLabel: "Create project", required: true });
  if (!name?.trim()) return null;
  try {
    const p = await api.createProject(name.trim());
    addProject(p);
    return p;
  } catch (e) {
    await errorDialog(e, "Cannot create the project");
    return null;
  }
}

/** A project's share of a list; project null is "No project". */
export interface ProjectGroup<T> {
  project: Project | null;
  items: T[];
}

/**
 * Items (agents, chats) by project: the project `first` (where one comes
 * from) on top, then the others by name, then those without a project (or
 * with one the list does not know). Empty groups are left out.
 */
export function groupByProject<T extends { project_id: string | null }>(items: T[], projects: Project[] | null, first = ""): ProjectGroup<T>[] {
  const list = [...(projects ?? [])].sort(byName);
  const top = list.findIndex((p) => p.id === first);
  if (top > 0) list.unshift(...list.splice(top, 1));
  const known = new Set(list.map((p) => p.id));
  const groups: ProjectGroup<T>[] = [...list, null].map((project) => ({
    project,
    items: items.filter((it) => (project ? it.project_id === project.id : !it.project_id || !known.has(it.project_id))),
  }));
  return groups.filter((g) => g.items.length > 0);
}
