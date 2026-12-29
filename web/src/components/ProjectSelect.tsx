import { newProjectPrompt, projectLabel, useProjects } from "../projects";

const NEW = "\u0000new";

/** Picks one of the owner's projects ("" for none), or creates one. */
export function ProjectSelect(props: { value: string; onChange: (id: string) => void; disabled?: boolean; id?: string; style?: string }) {
  const projects = useProjects();
  return (
    <select
      id={props.id}
      style={props.style}
      value={props.value}
      disabled={props.disabled}
      onChange={async (e) => {
        const box = e.target as HTMLSelectElement;
        const v = box.value;
        if (v !== NEW) {
          props.onChange(v);
          return;
        }
        box.value = props.value; // until there is a new one
        const p = await newProjectPrompt();
        if (p) props.onChange(p.id);
      }}
    >
      <option value="">No project</option>
      {(projects ?? []).map((p) => (
        <option value={p.id}>{projectLabel(p, projects)}</option>
      ))}
      <option value={NEW}>New project…</option>
    </select>
  );
}
