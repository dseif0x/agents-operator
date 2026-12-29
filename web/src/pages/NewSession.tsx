import { useEffect, useMemo, useState } from "preact/hooks";
import { api, type Account, type K8sAccess, type CreateSessionRequest, type GitHubRepo, type Repo, type Session, type SessionDefaults, type Skill, type Toleration, type User } from "../api";
import { Nav } from "../components/Nav";
import { ProjectSelect } from "../components/ProjectSelect";
import { Link, navigate } from "../router";

/** The account kinds Claude Code and Codex sessions sign in with (one each). */
const SIGN_IN_KINDS: Record<string, string[]> = {
  claude: ["anthropic_api_key", "claude_oauth_token", "claude_login"],
  codex: ["openai_api_key", "codex_login"],
};
/** The account kinds OpenCode gets as providers (all of them). */
const PROVIDER_KINDS = ["anthropic_api_key", "openai_api_key", "openai_compatible", "unjailed"];

/** Parse one repo per line: `url [branch] [path]`. */
export function parseRepos(text: string): { repos: Repo[]; error?: string } {
  const repos: Repo[] = [];
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const parts = line.split(/\s+/);
    if (parts.length > 3) return { repos, error: `too many fields: ${line}` };
    const r: Repo = { url: parts[0], path: "" };
    if (parts[1]) r.branch = parts[1];
    if (parts[2]) r.path = parts[2];
    repos.push(r);
  }
  return { repos };
}

/** Parse `key=value` lines (a bare key means an empty value). */
export function parseKeyValues(text: string): { values: Record<string, string>; error?: string } {
  const values: Record<string, string> = {};
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const i = line.indexOf("=");
    const key = (i < 0 ? line : line.slice(0, i)).trim();
    if (!key) return { values, error: `missing key: ${line}` };
    values[key] = i < 0 ? "" : line.slice(i + 1).trim();
  }
  return { values };
}

/**
 * Parse one toleration per line: `key=value:Effect`, `key:Effect`, `key`
 * or `*` (tolerate every taint). A value means operator Equal, no value
 * means Exists. `:NoExecute/30` limits how long the pod stays after the
 * taint appears.
 */
export function parseTolerations(text: string): { tolerations: Toleration[]; error?: string } {
  const tolerations: Toleration[] = [];
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const m = /^([^=:\s]*)(?:=([^:\s]*))?(?::([A-Za-z]+)(?:\/(\d+))?)?$/.exec(line);
    if (!m) return { tolerations, error: `cannot parse toleration: ${line}` };
    const [, key, value, effect, seconds] = m;
    const t: Toleration = {};
    if (key && key !== "*") t.key = key;
    if (value !== undefined) {
      t.operator = "Equal";
      t.value = value;
    } else {
      t.operator = "Exists";
    }
    if (effect) t.effect = effect as Toleration["effect"];
    if (seconds !== undefined) t.tolerationSeconds = Number(seconds);
    tolerations.push(t);
  }
  return { tolerations };
}

/** The line form of a toleration, inverse of parseTolerations. */
export function formatToleration(t: Toleration): string {
  return `${t.key || "*"}${t.operator === "Equal" ? "=" + (t.value ?? "") : ""}${t.effect ? ":" + t.effect : ""}${
    t.tolerationSeconds !== undefined ? "/" + t.tolerationSeconds : ""
  }`;
}

const keyValueLines = (m: Record<string, string | undefined> | undefined, skip: string[] = []) =>
  Object.entries(m || {})
    .filter(([k, v]) => !skip.includes(k) && v !== undefined)
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");

// NewSession creates a session, or with `edit` set (a session id) replaces
// the settings of a stopped one: same form, the fields that shape the
// volume (agent, PVC size, storage class) locked.
export function NewSession(props: { user: User; onLogout: () => void; embedded?: boolean; edit?: string }) {
  const editing = !!props.edit;
  const [agents, setAgents] = useState<string[]>(["claude", "opencode", "codex", "shell"]);
  const [name, setName] = useState("");
  const [agent, setAgent] = useState("claude");
  // A new agent from a project's menu comes with ?project=<id>. In the
  // settings the project moves with its own request (no restart).
  const [project, setProject] = useState(() => (editing ? "" : new URLSearchParams(location.search).get("project") || ""));
  const [loadedProject, setLoadedProject] = useState("");
  const [repos, setRepos] = useState("");
  // Where the agent starts under /workspace; fixed when the session is created.
  const [workDir, setWorkDir] = useState("");
  const [imageTag, setImageTag] = useState("");
  const [pvcSize, setPvcSize] = useState("");
  const [storageClass, setStorageClass] = useState("");
  const [cpu, setCpu] = useState("");
  const [memory, setMemory] = useState("");
  const [memoryRequest, setMemoryRequest] = useState("");
  const [env, setEnv] = useState("");
  const [runtimeClass, setRuntimeClass] = useState("");
  const [nodeSelector, setNodeSelector] = useState("");
  const [tolerations, setTolerations] = useState("");
  const [extended, setExtended] = useState("");
  const [k8sAccess, setK8sAccess] = useState<K8sAccess>("off");
  const [k8sNamespaces, setK8sNamespaces] = useState("");
  const [autonomous, setAutonomous] = useState(true);
  const [gitCredentials, setGitCredentials] = useState(true);
  const [offline, setOffline] = useState(false);
  // Off: every git account of the owner's. On: only the ones picked below.
  const [pickGitAccounts, setPickGitAccounts] = useState(false);
  const [gitAccounts, setGitAccounts] = useState<string[]>([]);
  const [notifications, setNotifications] = useState(true);
  const [directMessages, setDirectMessages] = useState(true);
  const [contextCompression, setContextCompression] = useState(false);
  const [egress, setEgress] = useState("");
  // Persona and agent definition are no longer in the form; an edit sends
  // back what the session has.
  const [persona, setPersona] = useState("");
  const [agentDefinition, setAgentDefinition] = useState("");
  const [aiAccount, setAIAccount] = useState("");
  const [accounts, setAccounts] = useState<Account[] | null>(null);
  // The owner's MCP servers and skills this agent gets.
  const [skillLibrary, setSkillLibrary] = useState<Skill[]>([]);
  const [mcpServers, setMCPServers] = useState<string[]>([]);
  const [skills, setSkills] = useState<string[]>([]);
  const [accountDefaults, setAccountDefaults] = useState<Record<string, string>>({});
  const [editable, setEditable] = useState<boolean | null>(editing ? null : true);
  // After saving the settings of a running session: restart now or later.
  const [restartPrompt, setRestartPrompt] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [defaults, setDefaults] = useState<SessionDefaults | null>(null);
  const [gh, setGh] = useState<{ configured: boolean; repos: GitHubRepo[]; error?: string } | null>(null);
  const [ghLoading, setGhLoading] = useState(false);
  const [query, setQuery] = useState("");

  const loadGitHub = (refresh = false) => {
    setGhLoading(true);
    api
      .githubRepos(refresh)
      .then(setGh)
      .catch((e) => setGh({ configured: true, repos: [], error: (e as Error).message }))
      .finally(() => setGhLoading(false));
  };

  useEffect(() => {
    api
      .sessions()
      .then((r) => {
        if (r.agents?.length) setAgents(r.agents);
        if (r.defaults) setDefaults(r.defaults);
      })
      .catch(() => undefined);
    Promise.all([api.accounts(), api.profile()])
      .then(([a, p]) => {
        setAccounts(a.accounts);
        setAccountDefaults(p.defaults);
      })
      .catch(() => setAccounts([]));
    api
      .skills()
      .then((r) => setSkillLibrary(r.skills))
      .catch(() => undefined);
    loadGitHub();
  }, []);

  useEffect(() => {
    if (!props.edit) return;
    api
      .session(props.edit)
      .then((s: Session) => {
        setName(s.name);
        setAgent(s.agent);
        setProject(s.project_id || "");
        setLoadedProject(s.project_id || "");
        setRepos(s.repos.map((r) => [r.url, r.branch, r.path].filter(Boolean).join(" ")).join("\n"));
        setWorkDir(s.work_dir || "");
        setImageTag(s.image_tag);
        setPvcSize(s.pvc_size);
        setStorageClass(s.storage_class);
        setCpu(s.resources?.limits?.cpu || "");
        setMemory(s.resources?.limits?.memory || "");
        setMemoryRequest(s.resources?.requests?.memory || "");
        setExtended(keyValueLines(s.resources?.limits, ["cpu", "memory"]));
        setEnv(keyValueLines(s.env));
        setRuntimeClass(s.runtime_class || "");
        setNodeSelector(keyValueLines(s.node_selector));
        setTolerations((s.tolerations || []).map(formatToleration).join("\n"));
        setK8sAccess(s.k8s_access || "off");
        setK8sNamespaces((s.k8s_namespaces || []).join(", "));
        setAutonomous(s.autonomous);
        setGitCredentials(s.git_credentials ?? true);
        setOffline(!!s.offline);
        setPickGitAccounts(s.pick_git_accounts ?? false);
        setGitAccounts(s.git_accounts || []);
        setNotifications(s.notifications ?? true);
        setDirectMessages(s.direct_messages ?? true);
        setContextCompression(s.context_compression ?? false);
        setEgress((s.egress || []).join("\n"));
        setPersona(s.persona || "");
        setAgentDefinition(s.agent_definition || "");
        setAIAccount(s.ai_account || "");
        setMCPServers(s.mcp_servers || []);
        setSkills(s.skills || []);
        setEditable(s.state !== "deleting");
      })
      .catch((e) => setError((e as Error).message));
  }, [props.edit]);

  // Search across name and description; the server already sorted by usage, then name.
  const filtered = useMemo(() => {
    const list = gh?.repos ?? [];
    const q = query.trim().toLowerCase();
    const terms = q ? q.split(/\s+/) : [];
    return list.filter((r) => terms.every((t) => r.full_name.toLowerCase().includes(t) || (r.description || "").toLowerCase().includes(t))).slice(0, 60);
  }, [gh, query]);

  const selectedUrls = useMemo(() => new Set(parseRepos(repos).repos.map((r) => r.url.toLowerCase())), [repos]);

  const addRepo = (r: GitHubRepo) => {
    const line = `${r.clone_url} ${r.default_branch}`;
    setRepos((cur) => (cur.trim() ? cur.replace(/\s*$/, "") + "\n" + line + "\n" : line + "\n"));
    if (!name) setName(r.full_name.split("/")[1] ?? "");
  };

  // "default 2 · up to 8": what a session gets without asking, and the most it may ask for.
  const range = (name: "cpu" | "memory") => {
    const d = defaults?.resources?.limits?.[name];
    const m = defaults?.max_resources?.limits?.[name] || d;
    if (!d) return "";
    return m && m !== d ? `default ${d} · up to ${m}` : `default ${d}, the maximum`;
  };
  const extendedCaps = Object.entries(defaults?.max_resources?.limits || {})
    .filter(([k, v]) => k !== "cpu" && k !== "memory" && v)
    .map(([k, v]) => `${k} up to ${v}`)
    .join(", ");

  const submit = async (e: Event) => {
    e.preventDefault();
    setError("");
    const parsed = parseRepos(repos);
    if (parsed.error) {
      setError(parsed.error);
      return;
    }
    setBusy(true);
    const req: CreateSessionRequest = { name, agent, repos: parsed.repos, autonomous, git_credentials: gitCredentials, notifications, direct_messages: directMessages, k8s_access: k8sAccess };
    req.pick_git_accounts = pickGitAccounts;
    req.git_accounts = pickGitAccounts ? gitAccounts : [];
    if (defaults?.offline || offline) req.offline = offline;
    if (SIGN_IN_KINDS[agent] || (agent === "opencode" && offline)) req.ai_account = aiAccount;
    else if (agent === "opencode") req.ai_account = "";
    if (agent !== "shell") {
      req.mcp_servers = mcpServers;
      req.skills = skills;
    }
    if (k8sAccess === "namespace" || k8sAccess === "namespace-only") {
      req.k8s_namespaces = k8sNamespaces
        .split(/[\s,]+/)
        .map((ns) => ns.trim())
        .filter(Boolean);
      if (!req.k8s_namespaces.length) {
        setError("namespace access needs at least one namespace");
        setBusy(false);
        return;
      }
    }
    if (agent !== "shell") {
      req.persona = persona;
      req.interface = "conversation";
    }
    if (agent === "opencode") {
      req.agent_definition = agentDefinition;
      req.context_compression = contextCompression;
    }
    req.egress = egress
      .split(/[\s,]+/)
      .map((d) => d.trim())
      .filter(Boolean);
    if (imageTag) req.image_tag = imageTag;
    if (pvcSize) req.pvc_size = pvcSize;
    if (storageClass) req.storage_class = storageClass;
    const ext = parseKeyValues(extended);
    if (ext.error) {
      setError(ext.error);
      setBusy(false);
      return;
    }
    if (cpu || memory || memoryRequest || Object.keys(ext.values).length) {
      req.resources = {
        requests: memoryRequest ? { memory: memoryRequest } : {},
        limits: { ...ext.values, cpu: cpu || undefined, memory: memory || undefined },
      };
    }
    const envMap: Record<string, string> = {};
    for (const line of env.split("\n")) {
      const t = line.trim();
      if (!t || t.startsWith("#")) continue;
      const i = t.indexOf("=");
      if (i <= 0) {
        setError(`bad env line: ${t}`);
        setBusy(false);
        return;
      }
      envMap[t.slice(0, i).trim()] = t.slice(i + 1);
    }
    if (Object.keys(envMap).length) req.env = envMap;
    if (runtimeClass.trim()) req.runtime_class = runtimeClass.trim();
    const sel = parseKeyValues(nodeSelector);
    const tol = parseTolerations(tolerations);
    if (sel.error || tol.error) {
      setError(sel.error || tol.error || "");
      setBusy(false);
      return;
    }
    if (Object.keys(sel.values).length) req.node_selector = sel.values;
    if (tol.tolerations.length) req.tolerations = tol.tolerations;
    if (!props.edit && project) req.project_id = project;
    try {
      if (props.edit && project !== loadedProject) {
        await api.setSessionProject(props.edit, project);
        setLoadedProject(project);
      }
      const s = props.edit ? await api.updateSession(props.edit, req) : await api.createSession(req);
      if (props.edit && (s.state === "running" || s.state === "creating")) {
        setRestartPrompt(s.id);
        setBusy(false);
        return;
      }
      navigate(`/sessions/${s.id}`);
    } catch (err) {
      setError((err as Error).message);
      setBusy(false);
    }
  };

  return (
    <div class={`page ${props.embedded ? "embedded" : ""}`}>
      {!props.embedded && <Nav user={props.user} onLogout={props.onLogout} />}
      <form class="card" onSubmit={submit} style="max-width:720px">
        <h3 style="margin:0">{editing ? "Agent settings" : "New agent"}</h3>
        {editing && editable === false && <div class="banner error" style="position:static;margin-top:8px">This session is being deleted.</div>}
        {restartPrompt && (
          <div class="restart-prompt" role="dialog">
            <div>
              <strong>Settings saved.</strong> They apply when the agent restarts, notifications right away. Its workspace and conversation stay.
            </div>
            <div class="restart-actions">
              <button
                type="button"
                class="btn primary"
                onClick={async () => {
                  try {
                    await api.restartSession(restartPrompt);
                  } catch (e) {
                    setError((e as Error).message);
                    return;
                  }
                  navigate(`/sessions/${restartPrompt}`);
                }}
              >
                Restart now
              </button>
              <button type="button" class="btn" onClick={() => navigate(`/sessions/${restartPrompt}`)}>
                Restart later
              </button>
            </div>
          </div>
        )}
        {editing && editable && (
          <p class="muted" style="margin:6px 0 0;font-size:13px">
            Changes apply when the agent restarts. The agent, PVC size and storage class are fixed: they shape the volume and the CLI state on it. Repositories
            added here are cloned on the next start; removed ones stay on disk.
          </p>
        )}
        <div class="form-grid">
          <div>
            <label>Name</label>
            <input value={name} onInput={(e) => setName((e.target as HTMLInputElement).value)} placeholder="fix-login-bug" required autoFocus />
          </div>
          <div>
            <label>Agent</label>
            <select
              value={agent}
              onChange={(e) => {
                setAgent((e.target as HTMLSelectElement).value);
                setAIAccount("");
              }}
              disabled={editing}
            >
              {agents.map((a) => (
                <option value={a}>{a}</option>
              ))}
            </select>
          </div>
        </div>
        <div>
          <label for="project">Project</label>
          <ProjectSelect id="project" value={project} onChange={setProject} />
        </div>
        <AccountChoice agent={agent} offline={offline} accounts={accounts} defaults={accountDefaults} value={aiAccount} onChange={setAIAccount} />
        {gh?.configured && (
          <div class="repo-browser">
            <label style="margin-top:14px">Browse your GitHub repositories</label>
            <div class="row">
              <input
                value={query}
                onInput={(e) => setQuery((e.target as HTMLInputElement).value)}
                placeholder="Search by name or description…"
                style="flex:1"
              />
              <button type="button" class="btn small" onClick={() => loadGitHub(true)} disabled={ghLoading} title="Reload from GitHub">
                {ghLoading ? "…" : "↻"}
              </button>
            </div>
            {gh.error && <div class="error">{gh.error}</div>}
            <ul class="repo-list">
              {filtered.map((r) => {
                const selected = selectedUrls.has(r.clone_url.toLowerCase()) || selectedUrls.has(r.ssh_url?.toLowerCase());
                return (
                  <li key={r.full_name}>
                    <button type="button" class={`repo-row ${selected ? "selected" : ""}`} onClick={() => !selected && addRepo(r)} disabled={selected}>
                      <span class="repo-name">
                        {r.full_name}
                        {r.private && <span class="badge">private</span>}
                        {r.archived && <span class="badge">archived</span>}
                        {r.uses > 0 && <span class="badge agent">used {r.uses}×</span>}
                      </span>
                      {r.description && <span class="repo-desc">{r.description}</span>}
                    </button>
                  </li>
                );
              })}
              {!ghLoading && filtered.length === 0 && <li class="muted" style="padding:8px">No repositories match.</li>}
              {ghLoading && gh.repos.length === 0 && <li class="muted" style="padding:8px">Loading repositories…</li>}
            </ul>
          </div>
        )}
        <label>Repositories (one per line: url, optional branch, optional directory name)</label>
        <textarea
          value={repos}
          onInput={(e) => setRepos((e.target as HTMLTextAreaElement).value)}
          placeholder={"git@github.com:you/app.git main\nhttps://github.com/you/shared-lib.git\ngit@github.com:you/infra.git main infra-repo"}
          spellcheck={false}
        />
        <div class="muted" style="font-size:12px;margin-top:3px">
          Each repo is cloned into <code>/workspace/&lt;directory&gt;</code> (default: the repo name).{" "}
          {editing ? (
            <>
              This agent starts in <code>/workspace{workDir ? "/" + workDir : ""}</code>; changing the list does not move it.
            </>
          ) : (
            <>
              With exactly one repo the agent starts inside it, otherwise in <code>/workspace</code> next to an AGENTS.md that lists them. Leave empty
              for a blank workspace.
            </>
          )}
        </div>
        <div class="checkbox">
          <input id="auto" type="checkbox" checked={autonomous} onChange={(e) => setAutonomous((e.target as HTMLInputElement).checked)} />
          <label for="auto" style="margin:0;color:inherit">
            Autonomous (skip permission prompts; Claude gets <code>--dangerously-skip-permissions</code>)
          </label>
        </div>
        {(defaults?.offline || offline) && (
          <div class="checkbox">
            <input id="offline" type="checkbox" checked={offline} onChange={(e) => setOffline((e.target as HTMLInputElement).checked)} />
            <label for="offline" style="margin:0;color:inherit">
              Offline: no internet and no DNS. The agent reaches only what this hub opens for offline sessions (the local model
              gateway), plus the addresses and MCP servers picked below. It gets no Kubernetes access, only git accounts you pick,
              no AI account without an endpoint of its own, and it cannot post in chats. Repos are cloned only from addresses it
              can reach
            </label>
          </div>
        )}
        <div class="checkbox">
          <input id="gitcreds" type="checkbox" checked={gitCredentials} onChange={(e) => setGitCredentials((e.target as HTMLInputElement).checked)} />
          <label for="gitcreds" style="margin:0;color:inherit">
            Git credentials for the agent (your git accounts). Off: the repos are still cloned with them, but the agent can only
            commit, not push or use <code>gh</code>
          </label>
        </div>
        <div class="checkbox">
          <input id="pickgit" type="checkbox" checked={pickGitAccounts} onChange={(e) => setPickGitAccounts((e.target as HTMLInputElement).checked)} />
          <label for="pickgit" style="margin:0;color:inherit">
            Only some of your git accounts. Off: every git account, also ones you add later. On: the repos are cloned with the
            accounts picked below and the agent gets no other; with none picked it has no git account at all
          </label>
        </div>
        {pickGitAccounts && (
          <Picks
            label="Git accounts"
            empty="No git accounts yet."
            items={(accounts ?? [])
              .filter((a) => a.kind === "git_https" || a.kind === "git_ssh")
              .map((a) => ({ id: a.id, name: a.host || a.name, detail: a.kind === "git_ssh" ? "SSH key" : "HTTPS token" }))}
            value={gitAccounts}
            onChange={setGitAccounts}
          />
        )}
        {agent === "opencode" && (
          <div class="checkbox">
            <input id="compress" type="checkbox" checked={contextCompression} onChange={(e) => setContextCompression((e.target as HTMLInputElement).checked)} />
            <label for="compress" style="margin:0;color:inherit">
              Context compression with{" "}
              <a href="https://github.com/ranxianglei/billion-context" target="_blank" rel="noreferrer">
                billion-context
              </a>{" "}
              instead of OpenCode's compaction: the model folds older parts of the conversation into summaries as the context fills
              and can unfold them again
            </label>
          </div>
        )}
        {agent !== "shell" && (
          <>
            <Picks
              label="MCP servers"
              empty="No MCP servers yet."
              items={(accounts ?? []).filter((a) => a.kind === "mcp_server").map((a) => ({ id: a.id, name: a.name, detail: a.base_url ?? "" }))}
              value={mcpServers}
              onChange={setMCPServers}
            />
            <Picks
              label="Skills"
              empty="No skills yet."
              items={skillLibrary.map((s) => ({ id: s.id, name: s.name, detail: s.description }))}
              value={skills}
              onChange={setSkills}
            />
          </>
        )}
        {!!(defaults?.egress_allowed?.length || egress) && (
          <div>
            <label for="egress">Local network access</label>
            <textarea
              id="egress"
              value={egress}
              onInput={(e) => setEgress((e.target as HTMLTextAreaElement).value)}
              placeholder={"192.168.1.10\n192.168.1.20:8080\n192.168.2.0/24"}
              spellcheck={false}
            />
            <div class="muted" style="font-size:12px;margin-top:3px">
              Addresses on your network the agent may reach, one per line: an IP or CIDR, optionally with a port (TCP and UDP; every port
              without one). Everything else private stays blocked. Allowed ranges: {(defaults?.egress_allowed || []).join(", ") || "none"}.
            </div>
          </div>
        )}
        {(defaults?.service_account || defaults?.k8s_sandbox) && (
          <div class="form-grid">
            <div>
              <label for="k8s">Kubernetes access</label>
              <select id="k8s" value={k8sAccess} onChange={(e) => setK8sAccess((e.target as HTMLSelectElement).value as K8sAccess)}>
                <option value="off">Off</option>
                {defaults.service_account && <option value="readonly">Read-only</option>}
                {defaults.service_account && defaults.k8s_namespace_write && <option value="namespace">Read-only + write in namespaces</option>}
                {defaults.service_account && defaults.k8s_namespace_write && <option value="namespace-only">Only its namespaces (read and write)</option>}
                {defaults.k8s_sandbox && <option value="sandbox">Sandbox cluster (vcluster)</option>}
              </select>
              <div class="muted" style="font-size:12px;margin-top:3px">
                {k8sAccess === "off" && "No cluster credentials in the pod."}
                {k8sAccess === "readonly" && (
                  <>
                    Mounts the read-only ServiceAccount <code>{defaults.service_account}</code>: <code>kubectl get</code>, <code>describe</code>, <code>logs</code>;
                    no Secrets, no changes.
                  </>
                )}
                {k8sAccess === "namespace" && "The session gets a ServiceAccount of its own: read-only everywhere the shared one may read, plus the edit role in the namespaces below."}
                {k8sAccess === "namespace-only" &&
                  "The session gets a ServiceAccount of its own with the edit role in the namespaces below and nothing else: it cannot read the rest of the cluster."}
                {k8sAccess === "sandbox" && (
                  <>
                    A virtual cluster of its own where the agent is cluster-admin, and no access to the real cluster. It keeps running while the session is stopped and
                    is deleted with it.{" "}
                    {defaults.sandbox_domain ? (
                      <>
                        Ingresses are published under <code>*.{dnsLabel(name)}.{defaults.sandbox_domain}</code>.
                      </>
                    ) : (
                      "Ingresses are not published on this hub."
                    )}
                  </>
                )}
              </div>
            </div>
            {(k8sAccess === "namespace" || k8sAccess === "namespace-only") && (
              <div>
                <label for="k8sns">{k8sAccess === "namespace" ? "Namespaces with write access" : "Namespaces"}</label>
                <input id="k8sns" value={k8sNamespaces} onInput={(e) => setK8sNamespaces((e.target as HTMLInputElement).value)} placeholder="dev, staging" spellcheck={false} />
                <div class="muted" style="font-size:12px;margin-top:3px">
                  Comma or space separated. The hub's own namespace and <code>kube-system</code> are refused; the namespaces must exist.
                </div>
              </div>
            )}
          </div>
        )}
        <details>
          <summary>Advanced: storage, resources, image, environment, notifications</summary>
          <div class="form-grid">
            <div>
              <label>PVC size</label>
              <input value={pvcSize} onInput={(e) => setPvcSize((e.target as HTMLInputElement).value)} placeholder={defaults?.pvc_size || "20Gi"} disabled={editing} />
            </div>
            <div>
              <label>Storage class</label>
              <input
                value={storageClass}
                onInput={(e) => setStorageClass((e.target as HTMLInputElement).value)}
                placeholder={defaults?.storage_class || "cluster default"}
                disabled={editing}
              />
            </div>
            <div>
              <label>CPU limit {range("cpu") && <span class="muted">({range("cpu")})</span>}</label>
              <input value={cpu} onInput={(e) => setCpu((e.target as HTMLInputElement).value)} placeholder={defaults?.resources?.limits?.cpu || "2"} />
            </div>
            <div>
              <label>Memory limit {range("memory") && <span class="muted">({range("memory")})</span>}</label>
              <input value={memory} onInput={(e) => setMemory((e.target as HTMLInputElement).value)} placeholder={defaults?.resources?.limits?.memory || "4Gi"} />
            </div>
            <div>
              <label>
                Memory reserved{" "}
                {defaults?.resources?.requests?.memory && <span class="muted">(default {defaults.resources.requests.memory})</span>}
              </label>
              <input
                value={memoryRequest}
                onInput={(e) => setMemoryRequest((e.target as HTMLInputElement).value)}
                placeholder={defaults?.resources?.requests?.memory || "512Mi"}
              />
              <div class="muted" style="font-size:12px;margin-top:3px">
                What the session really uses, e.g. 6Gi: the pod only lands on a node with that much free, and a node short of memory removes pods far above
                their reservation first. Never more than the limit.
              </div>
            </div>
            <div>
              <label>Runner image tag</label>
              <input value={imageTag} onInput={(e) => setImageTag((e.target as HTMLInputElement).value)} placeholder={defaults?.image_tag || "chart appVersion"} />
            </div>
          </div>
          <label>Extra environment (KEY=value per line, not secret)</label>
          <textarea value={env} onInput={(e) => setEnv((e.target as HTMLTextAreaElement).value)} placeholder="NODE_OPTIONS=--max-old-space-size=2048" />
          <div class="checkbox">
            <input id="notify" type="checkbox" checked={notifications} onChange={(e) => setNotifications((e.target as HTMLInputElement).checked)} />
            <label for="notify" style="margin:0;color:inherit">
              Push notifications on: your devices are told when this agent finishes a turn, asks a question or for a permission, or
              fails. Untick to stop them; the agent still shows under Needs you. Takes effect when saved, without a restart
            </label>
          </div>
          <div class="checkbox">
            <input id="direct" type="checkbox" checked={directMessages} onChange={(e) => setDirectMessages((e.target as HTMLInputElement).checked)} />
            <label for="direct" style="margin:0;color:inherit">
              Direct messages on: this agent can write to your other agents on its own (to hand over work or ask something) and they
              to it. Each pair talks in a chat you can read under Chats; a stopped agent gets its messages when you start it. Untick to
              keep this agent to itself and to the chats you put it in
            </label>
          </div>
        </details>
        <details>
          <summary>Advanced: scheduling (runtime class, node selector, tolerations)</summary>
          <div class="form-grid">
            <div>
              <label>Runtime class</label>
              <input
                value={runtimeClass}
                onInput={(e) => setRuntimeClass((e.target as HTMLInputElement).value)}
                placeholder={defaults?.runtime_class || "node default"}
              />
            </div>
          </div>
          <label>Extended resources (name=amount per line; whole numbers, request equals limit)</label>
          <textarea
            value={extended}
            onInput={(e) => setExtended((e.target as HTMLTextAreaElement).value)}
            placeholder={"nvidia.com/gpu=1\nhugepages-2Mi=64Mi"}
            spellcheck={false}
          />
          <div class="muted" style="font-size:12px;margin-top:3px">
            {extendedCaps ? `Limits: ${extendedCaps}. ` : ""}A GPU usually needs the matching toleration below.
          </div>
          <label>Node selector (key=value per line; added to the chart's)</label>
          <textarea
            value={nodeSelector}
            onInput={(e) => setNodeSelector((e.target as HTMLTextAreaElement).value)}
            placeholder={"kubernetes.io/arch=arm64\nnode-role.kubernetes.io/agents=true"}
            spellcheck={false}
          />
          <label>Tolerations (one per line; added to the chart's)</label>
          <textarea
            value={tolerations}
            onInput={(e) => setTolerations((e.target as HTMLTextAreaElement).value)}
            placeholder={"nvidia.com/gpu:NoSchedule\nagents=true:NoSchedule\nnode.kubernetes.io/unreachable:NoExecute/300"}
            spellcheck={false}
          />
          <div class="muted" style="font-size:12px;margin-top:3px">
            <code>key=value:Effect</code> tolerates a taint with that value (operator Equal); <code>key:Effect</code> or a bare <code>key</code> tolerates any value
            (Exists); <code>*</code> tolerates every taint. Effects: NoSchedule, PreferNoSchedule, NoExecute; <code>:NoExecute/300</code> evicts after 300 s. Taint
            the node itself with <code>kubectl taint nodes &lt;node&gt; agents=true:NoSchedule</code>.
          </div>
        </details>
        {error && <div class="error">{error}</div>}
        <div class="row" style="margin-top:16px">
          <button class="btn primary" disabled={busy || editable === false || editable === null}>
            {busy ? (editing ? "Saving…" : "Creating…") : editing ? "Save settings" : "Create agent"}
          </button>
          <button type="button" class="btn" onClick={() => navigate(props.edit ? `/sessions/${props.edit}` : "/")}>
            Cancel
          </button>
        </div>
      </form>
    </div>
  );
}

/** The DNS label the hub derives from a session name (reconcile.Hostname). */
function dnsLabel(name: string): string {
  let h = name.trim().toLowerCase().replace(/[^a-z0-9-]+/g, "-").replace(/^-+|-+$/g, "");
  if (h.length > 63) h = h.slice(0, 63).replace(/^-+|-+$/g, "");
  return h || "session";
}


// AccountChoice picks the account a Claude Code or Codex session signs in
// with, and says what OpenCode and shell sessions get instead.
function AccountChoice(props: {
  agent: string;
  offline?: boolean;
  accounts: Account[] | null;
  defaults: Record<string, string>;
  value: string;
  onChange: (id: string) => void;
}) {
  if (!props.accounts) return null;
  const kinds = SIGN_IN_KINDS[props.agent];
  if (!kinds && props.agent === "opencode" && props.offline) {
    // Offline: accounts without an endpoint of their own stay out of the
    // pod, and the session may be limited to one (a key for local models).
    const local = props.accounts.filter((a) => PROVIDER_KINDS.includes(a.kind) && a.has_value && a.base_url);
    return (
      <div>
        <label>Account (offline)</label>
        <select value={props.value} onChange={(e) => props.onChange((e.target as HTMLSelectElement).value)}>
          <option value="">Every account with its own endpoint ({local.length})</option>
          {local.map((a) => (
            <option value={a.id}>Only {a.name}</option>
          ))}
        </select>
        <div class="muted" style="font-size:12px;margin-top:3px">
          A gateway key reaches every model the gateway offers, cloud models included. For local models only, pick an account
          whose key is limited to them.
        </div>
      </div>
    );
  }
  if (!kinds) {
    const providers = props.accounts.filter((a) => PROVIDER_KINDS.includes(a.kind) && a.has_value);
    const text =
      props.agent === "opencode"
        ? providers.length
          ? `OpenCode gets all ${providers.length} of your API key and endpoint accounts as providers: ${providers.map((a) => a.name).join(", ")}.`
          : "OpenCode gets your API key and endpoint accounts as providers; you have none yet."
        : props.agent === "shell"
          ? "A shell session gets all of your AI accounts."
          : "";
    return text ? <div class="muted" style="font-size:12px;margin-top:6px">{text}</div> : null;
  }
  const options = props.accounts.filter((a) => kinds.includes(a.kind));
  const label = props.agent === "codex" ? "Codex" : "Claude Code";
  if (!options.length) {
    return (
      <div class="muted" style="font-size:12px;margin-top:6px">
        No {label} account yet: add one on the <Link href="/account">account page</Link>.
      </div>
    );
  }
  const def = options.find((a) => a.id === props.defaults[props.agent]) ?? options[0];
  return (
    <div>
      <label>{label} account</label>
      <select value={props.value} onChange={(e) => props.onChange((e.target as HTMLSelectElement).value)}>
        <option value="">Your default ({def.name})</option>
        {options.map((a) => (
          <option value={a.id}>{a.name}</option>
        ))}
      </select>
    </div>
  );
}

/** A checklist of the owner's MCP servers or skills for the agent. */
function Picks(props: { label: string; empty: string; items: { id: string; name: string; detail: string }[]; value: string[]; onChange: (ids: string[]) => void }) {
  const toggle = (id: string, on: boolean) => props.onChange(on ? [...props.value, id] : props.value.filter((x) => x !== id));
  return (
    <div>
      <label>{props.label}</label>
      {props.items.length === 0 ? (
        <div class="muted" style="font-size:13px">
          {props.empty} Add them in <Link href="/account">Account</Link>.
        </div>
      ) : (
        <div class="member-picks">
          {props.items.map((it) => (
            <label class="member-pick">
              <input type="checkbox" checked={props.value.includes(it.id)} onChange={(e) => toggle(it.id, (e.target as HTMLInputElement).checked)} />
              <span>
                {it.name} {it.detail && <span class="muted">· {it.detail}</span>}
              </span>
            </label>
          ))}
        </div>
      )}
    </div>
  );
}
