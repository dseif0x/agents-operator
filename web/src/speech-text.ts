// Where dictated text goes in a message field (speech.tsx). All of it is
// arithmetic on strings and cursor positions: no field, no microphone.

/**
 * insertText puts text into a field's value at the cursor, or over the
 * selection, with a space where it would otherwise touch a word. Without
 * the field (or a cursor in it) the text goes to the end.
 */
export function insertText(el: HTMLTextAreaElement | null, value: string, text: string): { value: string; caret: number } {
  const start = Math.min(el?.selectionStart ?? value.length, value.length);
  const end = Math.max(start, Math.min(el?.selectionEnd ?? start, value.length));
  const before = value.slice(0, start);
  const after = value.slice(end);
  const head = before + (before && !/\s$/.test(before) ? " " : "") + text;
  return { value: head + (after && !/^\s/.test(after) ? " " : "") + after, caret: head.length };
}

/**
 * LiveText is a live dictation's place in a field: the owner's text before
 * and after it, and between them the words as the service has them right
 * now. The field's value is before + shown + after, and every new version
 * of the words replaces shown; the rest belongs to the owner.
 *
 * The owner may type while the words come in. Typing anywhere before or
 * after them is followed (liveFollow); changing the words themselves ends
 * the dictation, and the field stays as the owner left it.
 */
export interface LiveText {
  before: string;
  shown: string;
  after: string;
  /** What was selected when the dictation began: the first words replace it, Cancel brings it back. */
  replaced: string;
  /** Whether a space was put before or after the words, so that Cancel takes it out again. */
  lead: boolean;
  trail: boolean;
}

/** liveStart begins a dictation at the cursor of a field, or over its selection. */
export function liveStart(value: string, start: number, end: number): LiveText {
  const selected = value.slice(start, end);
  return { before: value.slice(0, start), shown: selected, after: value.slice(end), replaced: selected, lead: false, trail: false };
}

/** liveValue is the field's value with the words in it. */
export function liveValue(l: LiveText): string {
  return l.before + l.shown + l.after;
}

/**
 * liveFollow brings l up to date with what the owner did to the field since
 * the words were last written: value is the field's value now, caret its
 * cursor. The words and all the text on one side of them have to be as they
 * were; then the other side is the owner's edit. The cursor says which side
 * when the text alone does not (a letter typed next to the same letter).
 * Null: the words themselves were changed, or the whole field was (sent,
 * cleared), and the dictation has lost its place.
 */
export function liveFollow(l: LiveText, value: string, caret: number): LiveText | null {
  if (value === liveValue(l)) return l;
  // Typing leaves everything after the cursor as it was.
  const tail = l.shown + l.after;
  if (value.length - caret >= tail.length && value.endsWith(tail)) return { ...l, before: value.slice(0, value.length - tail.length) };
  const head = l.before + l.shown;
  if (caret >= head.length && value.startsWith(head)) return { ...l, after: value.slice(head.length) };
  return null;
}

/**
 * liveShow puts a new version of the words in place of the last one, with
 * a space where they would otherwise touch the owner's text. An empty
 * version before anything was said changes nothing (and keeps a selection).
 */
export function liveShow(l: LiveText, text: string): LiveText {
  if (text === l.shown || (!text && l.shown === l.replaced)) return l;
  let { before, after, lead, trail } = l;
  if (text && !lead && before && !/\s$/.test(before)) {
    before += " ";
    lead = true;
  }
  if (text && !trail && after && !/^\s/.test(after)) {
    after = " " + after;
    trail = true;
  }
  return { ...l, before, after, lead, trail, shown: text };
}

/** liveCancel takes the words out again: the field as it would be without the dictation. */
export function liveCancel(l: LiveText): LiveText {
  return {
    before: l.lead && l.before.endsWith(" ") ? l.before.slice(0, -1) : l.before,
    shown: l.replaced,
    after: l.trail && l.after.startsWith(" ") ? l.after.slice(1) : l.after,
    replaced: l.replaced,
    lead: false,
    trail: false,
  };
}

/**
 * liveCaret is where a cursor at caret in prev belongs once the field shows
 * next: a cursor in the owner's text stays with that text, one in or at the
 * end of the words goes to their end, so the owner's typing is never split
 * by words that arrive.
 */
export function liveCaret(prev: LiveText, caret: number, next: LiveText): number {
  const start = prev.before.length;
  const end = start + prev.shown.length;
  if (caret > end) return liveValue(next).length - (liveValue(prev).length - caret);
  if (caret < start || (caret === start && prev.shown !== "")) return Math.min(caret, next.before.length);
  return next.before.length + next.shown.length;
}
