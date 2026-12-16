// Loaded only when the reader opens search with folded history.
import { api, sessionPath } from "./api";
import type { Item, ItemsPage } from "./types";

/** A fold's steps, page by page (useTranscript's expandFold reads the same). */
export async function loadFold(mid: string, sid: string, fold: Item): Promise<Item[]> {
  const through = fold.fold!.through_seq;
  let from = fold.seq;
  const out: Item[] = [];
  for (let n = 0; n < 20; n++) {
    const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?from_seq=${from}&through_seq=${through}&lazy_images=1`);
    out.push(...(p.items ?? []));
    if (!p.more || !p.items?.length) break;
    from = p.items[p.items.length - 1].seq + 1;
  }
  return out;
}

/** At most this much of a chat's folded work is fetched for its search (text and tool input, in UTF-16 units). */
export const FOLD_SEARCH_BUDGET = 4 << 20;

/** The size a page of a fold's items counts against the budget. */
export function foldItemsSize(items: readonly Item[]): number {
  let n = 0;
  for (const i of items) n += (i.text?.length ?? 0) + (i.tool_input === undefined ? 0 : JSON.stringify(i.tool_input).length);
  return n;
}

/** How fetching a chat's folds for its search ended: every one in, some failed, the budget ran out, or it was stopped. */
export interface FoldFetchOutcome {
  failed: number;
  capped: boolean;
  stopped: boolean;
}

/** Fetches the steps of `folds` (the work the hub folded, #6281) for search in chat: the newest first, `concurrency` at
 *  a time, each through `load` (the pages a fold's own opening reads), until `budget` is spent or `stopped()`. Each fold
 *  that comes in goes to `onFold`; a fold that fails counts and the others go on. */
export async function fetchFoldsForSearch(o: {
  folds: readonly Item[];
  load: (fold: Item) => Promise<Item[]>;
  onFold: (fold: Item, items: Item[]) => void;
  stopped: () => boolean;
  budget?: number;
  concurrency?: number;
}): Promise<FoldFetchOutcome> {
  const queue = [...o.folds].filter((f) => f.kind === "fold" && f.fold).sort((a, b) => b.seq - a.seq);
  let left = o.budget ?? FOLD_SEARCH_BUDGET;
  let failed = 0;
  let capped = false;
  const worker = async () => {
    for (let f = queue.shift(); f; f = queue.shift()) {
      if (o.stopped()) return;
      if (left <= 0) {
        capped = true;
        return;
      }
      try {
        const items = await o.load(f);
        if (o.stopped()) return;
        left -= foldItemsSize(items);
        o.onFold(f, items);
      } catch {
        failed++;
      }
    }
  };
  await Promise.all(Array.from({ length: Math.max(1, o.concurrency ?? 2) }, worker));
  return { failed, capped: capped || (left <= 0 && queue.length > 0), stopped: o.stopped() };
}
