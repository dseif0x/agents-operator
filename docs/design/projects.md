# Projects

Status: draft, for discussion. Built in steps (see "Steps"); nothing here
changes for an owner who never creates a project.

A project is a folder for agents and chats: "everything for the website
relaunch", "the home assistant", "the client X work". With five agents
the flat sidebar is fine. With thirty it is about 1700 px of rows sorted
by activity, the chats end up far below, and the order jumps whenever an
agent does something. Owners who work on several things at once need to
see them apart without losing sight of who is waiting for them.

## Principles

- **Without projects everything looks exactly as today**: the sidebar has
  "Needs you", "Agents" and "Chats", nothing else. Owners who never create
  a project notice nothing.
- **"Needs you" stays global, at the top.** Someone working on several
  projects at once must not miss a question because its project is
  collapsed.
- **Change only what the number of agents makes worse.** Places that show
  one agent or one chat stay as they are.
- Existing building blocks only: no component library, no drag and drop.

## Model

- `projects`: `id`, `owner_id`, `name`, `created_at`. The name is unique
  per owner (case-insensitive) and checked like a chat name (1 to 80
  characters, white space collapsed).
- `sessions.project_id` and `chats.project_id`: nullable, with two
  foreign keys each. `project_id` → `projects (id)` `ON DELETE SET NULL`:
  deleting a project leaves its agents and chats where they are, without
  a project. `(project_id, owner_id)` → `projects (id, owner_id)`,
  checked at the end of the transaction: a row can only point at a
  project of its own owner. (One composite key with `ON DELETE SET NULL
  (project_id)` would do both, but the column list needs PostgreSQL 15;
  this works on 14.)
- **Projects in projects** (migration 00034): `projects.parent_id`, with
  the same two foreign keys, up to 5 levels (`store.MaxProjectDepth`).
  Names are unique among the projects of one parent. A project never goes
  into itself or one inside it; the check runs with the owner's row
  locked, so two moves at once cannot make a loop. Dissolving a project
  moves its agents, chats and projects to its parent (at the top level:
  out of any project), and is refused when a name there is taken.
- An agent or a chat is in at most one project. A chat may have members
  from other projects; its project is where the chat is listed, not a
  limit on who is in it.
- Migration 00027 (00026 is the session `origin_id` of the duplicate
  feature).

## API

| Route | What it does |
|---|---|
| `GET /api/v1/projects` | the owner's projects, by name |
| `POST /api/v1/projects` | `{"name", "parent_id"}` → `201` with the project; a taken name is `400`; without `parent_id` it is at the top level |
| `PATCH /api/v1/projects/{id}` | `{"name"}`: rename; `{"parent_id"}`: move with all that is in it (`""`: to the top level). One of the two per request |
| `DELETE /api/v1/projects/{id}` | dissolve: the project goes, what is in it moves to its parent (at the top level: agents and chats stay, without a project) |
| `PUT /api/v1/sessions/{id}/project` | `{"project_id": "…"}` moves an agent; `null` or `""` takes it out |

- **Create with a project:** `project_id` in `POST /sessions` and
  `POST /chats`. Duplicating an agent keeps its project.
- **Moving an agent has a route of its own.** `PATCH /sessions/{id}` is a
  full replacement of the settings: it validates repositories and the
  sandbox again, logs "settings changed" and offers a restart. Too much
  for a label, and an open settings form would overwrite a move made in
  the meantime. So the PATCH ignores `project_id`, and the PUT changes
  nothing else. It works in every state but `deleting` (`409`).
- **Moving a chat** uses the existing partial `PATCH /chats/{id}` with a
  new field `project_id` (`""` takes it out).
- A `project_id` that is not one of the caller's projects is `400`.

## Live updates

- `project_id` is part of the session and chat JSON, so a move reaches
  every open page with the existing `session` and `chat` events.
- A new event `project` carries `{"id", "project"}` when a project is
  created, renamed or moved, and `{"id", "parent_id"}` when it is deleted.
  The agents' and chats' `project_id` changes without an event per row, so
  a client that gets the deletion sets it to that parent (none without
  one) in its own lists.

## API tokens

- Every project route is for tokens that are not restricted
  (`tokenUser`), like the other routes that manage sessions and chats.
- A token restricted to sessions sees the `project_id` of its sessions,
  nothing more: no project names, no `project` events (the token event
  filter drops kinds it does not know).
- A token "for a whole project, including agents added later" is a
  separate question for later; today the token form only helps to pick
  the agents a project has now.

## UI

### Sidebar

- **Needs you** stays on top, flat, across projects. Each row shows the
  agent's project where it shows the role tag today, so one sees *where*
  someone waits without opening anything (it fits on a phone too).
- Below it, **one collapsible section per project**, alphabetical (no
  jumping folders). In a section first the agents, then the chats,
  separated by a thin line; real sub-folders "Agents"/"Chats" would add
  two headers and clicks for two to four entries each.
- A project inside another follows the agents and chats of the one around
  it. As soon as one project is inside another, the whole list is a folder
  tree: arrow and folder icon before the name, a line along what is in each
  folder, smaller rows. Collapsing a project hides what is inside too, and
  its header counts all of it. Without nesting the sidebar is plain
  sections, the same as before. Elsewhere (selects, pickers, the overview) a
  nested project goes by its path, "Client › Backend".
- Then **"No project"**: the agents and chats without one. With no
  projects at all there are no project sections, and "Agents" and
  "Chats" look exactly as today.
- A collapsed project header shows the number of agents and chats, a dot
  when one of its agents needs you, and the number of agents and chats
  with something unread.
  Collapsing is remembered (`localStorage`, one key per project). The
  project of the agent or chat that is open expands by itself.
- An empty project shows a short hint with "New agent".
- The header is a toggle button (chevron, name, counts) with **one "…"**
  next to it: New agent here, New chat here, Rename, Dissolve project.
  Section headers are buttons, so a second button cannot go inside; the
  menu is positioned fixed over the list, since the scrolling list would
  cut it off, and closes on Escape and on a click elsewhere.
- **Search** ignores "Needs you" and the rail's dot (it used to hide
  them). Matches expand their project; a match on a project's name shows
  the whole project.
- **Duplicates** (agents with the same `origin_id`) stay one block inside
  each list, as in "Agents" today.

### Moving things

- An agent: "Move to project…" in its "…" menu, and a "Project" field in
  its settings form (terminal and shell agents have no "…" menu). Both use
  the PUT route, so neither restarts anything.
- A chat: a "Project" row in the chat info.
- The agent's detail panel gets a "Project" row (with a link) and the
  list of chats it is in.

### Pickers that grow with the number of agents

- **New chat, members:** grouped by project, the project one comes from
  first (and preselected as the chat's project), "all" per group, and a
  search field.
- **Chat info, add member:** stays a native select, with an `optgroup`
  per project; on a phone the native control beats a custom menu.
- **New routine, target:** grouped by project; the menu scrolls.
- **New API token, agents:** grouped like the new chat; the group header
  says "all current agents of X", since agents added later do not join.
- **New agent:** a "Project" select, preset when coming from a project's
  menu (`/new?project=<id>`).

### Overview

`/projects` is a page of its own with one card per project: its agents
with their state, who needs you, the last answer and how long it has been
quiet. A route of its own because `/` on a phone shows only the sidebar.

### Left as is

The icon rail, tabs, the conversation, `@` completion, "Waiting for
replies", the member list and the terminal page do not depend on how many
agents there are.

**Rejected:** a project switcher at the top of the sidebar (only one
project visible, like workspaces in Slack). It focuses, but hides the
questions of the other projects, which is the opposite of working on
several at once.

## Steps

1. Projects as a vertical slice: model, API, `project` event, the
   project field when creating and in the settings, simple project
   sections in the sidebar, the overview page.
2. Project header menu, "Move to project…", the project in "Needs you",
   project and chats in the agent's detail panel.
3. Grouped pickers: new chat, add member, new routine, API token.

## Later

- An order of one's own for projects (one request with the whole list,
  not "up"/"down" per project, which gets tangled with two windows open).
- A project filter on the Routines page; "All routines" grouped by
  target.
- The project in push notification titles ("Project · Chat · Author").
- Tokens for a whole project.
