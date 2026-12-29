// The loaded part of a conversation, as a list ordered by id.
import type { ConvItem, SubSteps } from "./api";

/** The list with an item that changed (or is gone) worked in. */
export function putItem(cur: ConvItem[], it: ConvItem): ConvItem[] {
  // A sub-agent's items are not in the list; its tool call counts them.
  if (it.data?.parent) return cur;
  const i = cur.findIndex((x) => x.key === it.key);
  if (it.status === "deleted") return i < 0 ? cur : cur.filter((_, j) => j !== i);
  if (i < 0) return [...cur, it].sort((a, b) => a.id - b.id);
  if (new Date(cur[i].updated_at) > new Date(it.updated_at) && cur[i].id === it.id) return cur;
  const next = cur.slice();
  // Events carry the item as stored, without the count of its sub-agent.
  next[i] = { ...it, sub: it.sub ?? cur[i].sub };
  return next;
}

/** The list with a sub-agent's new count on its tool call. */
export function putSub(cur: ConvItem[], key: string, sub: SubSteps): ConvItem[] {
  const i = cur.findIndex((x) => x.key === key);
  if (i < 0) return cur;
  const next = cur.slice();
  next[i] = { ...cur[i], sub };
  return next;
}

/** The newest page put in place of what is loaded. Older pages the reader
 *  fetched stay when the new page connects to them (kept: true); with a gap
 *  in between they go. */
export function newestPage(cur: ConvItem[] | null, page: ConvItem[]): { items: ConvItem[]; kept: boolean } {
  if (!cur?.length || !page.length || cur[cur.length - 1].id < page[0].id) return { items: page, kept: false };
  const older = cur.filter((x) => x.id < page[0].id);
  return { items: [...older, ...page], kept: older.length > 0 };
}
