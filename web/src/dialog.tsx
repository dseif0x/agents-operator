// Dialogs in the app's own style, in place of the browser's confirm(),
// prompt() and alert(): they follow the theme, say what is about to happen
// and name the action on the button. Each is a call that waits for the
// answer, so the place that asks stays as short as it was:
//
//   if (!(await confirmDialog({ title: "Delete it?", confirmLabel: "Delete", danger: true }))) return;
import { render } from "preact";
import { useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";

export interface ConfirmOptions {
  /** The question, short: "Delete Build bot?" */
  title: string;
  /** What follows from it, in a sentence. */
  message?: string;
  /** The action, by name: "Delete agent". */
  confirmLabel?: string;
  cancelLabel?: string;
  /** Something is lost: the button is in the danger colour and Cancel has the focus. */
  danger?: boolean;
}

export interface PromptOptions {
  title: string;
  message?: string;
  /** The field's label; without one the title names the field. */
  label?: string;
  initial?: string;
  placeholder?: string;
  confirmLabel?: string;
  cancelLabel?: string;
  /** An empty field cannot be confirmed. */
  required?: boolean;
}

export interface PromptCheckOptions extends PromptOptions {
  /** A tick box under the field; without a label there is none. */
  checkLabel?: string;
  checked?: boolean;
}

/** Ask a yes/no question; true when the owner confirmed. */
export async function confirmDialog(o: ConfirmOptions): Promise<boolean> {
  const a = await open({ title: o.title, message: o.message, confirmLabel: o.confirmLabel ?? "OK", cancelLabel: o.cancelLabel ?? "Cancel", danger: o.danger });
  return a !== null;
}

/** Ask for a line of text; null when the owner cancelled. */
export async function promptDialog(o: PromptOptions): Promise<string | null> {
  const a = await promptCheckDialog(o);
  return a ? a.value : null;
}

/** Ask for a line of text and, with a checkLabel, a yes/no beside it. */
export function promptCheckDialog(o: PromptCheckOptions): Promise<{ value: string; checked: boolean } | null> {
  return open({
    title: o.title,
    message: o.message,
    confirmLabel: o.confirmLabel ?? "OK",
    cancelLabel: o.cancelLabel ?? "Cancel",
    input: { label: o.label, initial: o.initial ?? "", placeholder: o.placeholder, required: !!o.required },
    check: o.checkLabel ? { label: o.checkLabel, initial: !!o.checked } : undefined,
  });
}

/** Say something the owner has to see. */
export async function alertDialog(o: { title: string; message?: string; confirmLabel?: string }): Promise<void> {
  await open({ title: o.title, message: o.message, confirmLabel: o.confirmLabel ?? "OK" });
}

/** Show an error that has no place of its own on the page. */
export function errorDialog(e: unknown, title = "That did not work"): Promise<void> {
  return alertDialog({ title, message: e instanceof Error ? e.message : String(e) });
}

interface Spec {
  title: string;
  message?: string;
  confirmLabel: string;
  /** Without one there is only the one button: a message. */
  cancelLabel?: string;
  danger?: boolean;
  input?: { label?: string; initial: string; placeholder?: string; required: boolean };
  check?: { label: string; initial: boolean };
}

interface Answer {
  value: string;
  checked: boolean;
}

/**
 * Show one dialog and wait for its answer; null is Cancel, Escape or a click
 * beside it. The dialog gets its own node under the body, so it needs no
 * host in the page and can be asked for from anywhere. The focus goes back
 * to where it was (when that is still on the page: a menu item that asked
 * is gone by then).
 */
function open(spec: Spec): Promise<Answer | null> {
  return new Promise((resolve) => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const host = document.createElement("div");
    document.body.appendChild(host);
    let closed = false;
    const close = (a: Answer | null) => {
      if (closed) return;
      closed = true;
      render(null, host);
      host.remove();
      if (opener?.isConnected) opener.focus();
      resolve(a);
    };
    render(<Dialog spec={spec} onClose={close} />, host);
  });
}

let count = 0;

function Dialog({ spec, onClose }: { spec: Spec; onClose: (a: Answer | null) => void }) {
  const id = useMemo(() => `dlg-${++count}`, []);
  const sheet = useRef<HTMLDivElement>(null);
  const [value, setValue] = useState(spec.input?.initial ?? "");
  const [checked, setChecked] = useState(spec.check?.initial ?? false);
  // A click beside the dialog cancels; a selection dragged out of the field
  // and let go there does not.
  const pressedBeside = useRef(false);
  const blocked = !!spec.input?.required && !value.trim();
  // The focus starts where Enter does no harm: in the field, else on Cancel
  // when something is lost, else on the action.
  const first: "input" | "cancel" | "confirm" = spec.input ? "input" : spec.danger && spec.cancelLabel ? "cancel" : "confirm";

  useLayoutEffect(() => {
    const el = sheet.current?.querySelector<HTMLElement>("[data-first]");
    el?.focus();
    if (el instanceof HTMLInputElement) el.select();
  }, []);

  const onKeyDown = (e: KeyboardEvent) => {
    // The dialog is modal: the page behind it gets none of its keys.
    e.stopPropagation();
    if (e.key === "Escape") {
      e.preventDefault();
      onClose(null);
      return;
    }
    // Enter still held from the key that opened the dialog answers nothing.
    if (e.key === "Enter" && e.repeat) e.preventDefault();
    if (e.key !== "Tab" || !sheet.current) return;
    // Tab stays in the dialog.
    const stops = [...sheet.current.querySelectorAll<HTMLElement>("input, button:not(:disabled)")];
    if (stops.length === 0) return;
    const at = document.activeElement;
    const edge = e.shiftKey ? stops[0] : stops[stops.length - 1];
    if (at === edge || !stops.includes(at as HTMLElement)) {
      e.preventDefault();
      (e.shiftKey ? stops[stops.length - 1] : stops[0]).focus();
    }
  };

  return (
    <div
      class="dlg"
      onKeyDown={onKeyDown}
      onMouseDown={(e) => (pressedBeside.current = e.target === e.currentTarget)}
      onClick={(e) => pressedBeside.current && e.target === e.currentTarget && onClose(null)}
    >
      <div ref={sheet} class="dlg-sheet" role={spec.input ? "dialog" : "alertdialog"} aria-modal="true" aria-labelledby={`${id}-title`} aria-describedby={spec.message ? `${id}-text` : undefined} tabIndex={-1}>
        {/* a form, so that Enter in the field is the action */}
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (!blocked) onClose({ value, checked });
          }}
        >
          <h2 class="dlg-title" id={`${id}-title`}>
            {spec.title}
          </h2>
          {spec.message && (
            <p class="dlg-text" id={`${id}-text`}>
              {spec.message}
            </p>
          )}
          {spec.input && (
            <>
              {spec.input.label && (
                <label class="dlg-label" for={`${id}-input`}>
                  {spec.input.label}
                </label>
              )}
              <input
                id={`${id}-input`}
                class="dlg-input"
                type="text"
                autocomplete="off"
                data-first={first === "input" ? "" : undefined}
                aria-labelledby={spec.input.label ? undefined : `${id}-title`}
                value={value}
                placeholder={spec.input.placeholder}
                onInput={(e) => setValue((e.target as HTMLInputElement).value)}
              />
            </>
          )}
          {spec.check && (
            <label class="dlg-check">
              <input type="checkbox" checked={checked} onChange={(e) => setChecked((e.target as HTMLInputElement).checked)} />
              <span>{spec.check.label}</span>
            </label>
          )}
          <div class="dlg-actions">
            {spec.cancelLabel && (
              <button type="button" class="sh-btn" data-first={first === "cancel" ? "" : undefined} onClick={() => onClose(null)}>
                {spec.cancelLabel}
              </button>
            )}
            <button type="submit" class={`sh-btn ${spec.danger ? "danger" : "primary"}`} data-first={first === "confirm" ? "" : undefined} disabled={blocked}>
              {spec.confirmLabel}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
