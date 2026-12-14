// Remembers each conversation's unpinned reading position across conversation switches and same-tab reloads.
// Partitioned by hub + credential fingerprint (including credentialEpoch) so another tab switching accounts or
// re-pairing never reads a previous identity's keys, lines, or positions.
// Cleared whenever the reader returns to the bottom (JumpPill / own send / retry), deletes the conversation, or signs out.
import { conversationDeleted, onConversationDeleted } from "./conversation-deleted";
import { FEED_CACHE_MAX_ITEMS, feedCacheScope, scopedKey, type FeedCache } from "./feed-cache";

export interface SavedReadingPlace {
  /** First visible [data-line] id, when measurable in the DOM. */
  line?: string;
  /** Offset of that line's top under the scroller's top (px). */
  offset: number;
  /** Distance from bottom (scrollHeight - scrollTop - clientHeight, px) as a fallback when no line matches. */
  gap: number;
}

/** Lower bound on row bottoms. Skip holes (empty or hidden lines) within the probed half.
 * Prepending history can also anchor to the last row when every row is above the view. */
export function readingAnchor(el: HTMLElement, prepend = false) {
  const top = el.getBoundingClientRect().top;
  const rows = el.querySelectorAll<HTMLElement>("[data-line]");
  let first, last;
  let lo = 0, hi = rows.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    for (let i = mid; i < hi; i++) {
      const child = rows[i].firstElementChild;
      const r = child?.getBoundingClientRect();
      if (!r || r.height <= 0) continue;
      const hit = { child, line: rows[i].dataset.line, offset: r.top - top };
      if (r.bottom > top + 1) first = hit;
      else {
        last = hit;
        lo = i + 1;
      }
      break;
    }
    // Unless the probe was above the viewport, only the left half can improve the result.
    if (lo <= mid) hi = mid;
  }
  return first ?? (prepend ? last : undefined);
}

const STORAGE_KEY = "persona.chatReadingPlaces.v1";
const MAX_ENTRIES = 50;
const memory = new Map<string, SavedReadingPlace>();
// Keep the most recently read window in this tab only. The normal two-turn cache
// cannot paint an older anchor on the first frame of an SPA return.
let lastWindow: FeedCache | undefined;

export function readingWindow(mid: string, sid: string, manager?: string): FeedCache | undefined {
  syncScope();
  if (lastWindow?.machineID === mid && lastWindow.sessionID === sid && (lastWindow.manager ?? "") === (manager ?? "")) return lastWindow;
}

let activeScope: string | null | undefined;
let owner: string | null = null;

function discardStoredPlaces() {
  try { sessionStorage.removeItem(STORAGE_KEY); } catch { /* Storage may be unavailable. */ }
}

function remember(key: string, { line, offset, gap }: SavedReadingPlace) {
  if (!Number.isFinite(gap) || gap < 0) return;
  memory.set(key, { ...(typeof line === "string" && line ? { line } : {}), offset: Number.isFinite(offset) ? offset : 0, gap });
}

function syncScope() {
  const scope = feedCacheScope();
  if (activeScope === scope) return;
  // A generation change in this tab also retires a sign-in that reused the same credentials.
  if (activeScope !== undefined) discardStoredPlaces();
  lastWindow = undefined;
  activeScope = scope;
  owner = scopedKey(scope, "reading-places");
  memory.clear();
  try {
    const raw = sessionStorage.getItem(STORAGE_KEY);
    if (!raw) return;
    const parsed = JSON.parse(raw);
    // Legacy entries had no owner. Only hydrate positions saved for this exact hub and sign-in.
    if (!owner || parsed?.owner !== owner) return discardStoredPlaces();
    if (!parsed.places || typeof parsed.places !== "object" || Array.isArray(parsed.places)) return;
    for (const [key, place] of Object.entries(parsed.places as Record<string, SavedReadingPlace>)) {
      if (place) remember(key, place);
    }
  } catch { /* Missing, disabled or malformed storage. */ }
}

function flush() {
  try {
    if (!owner) return;
    if (!memory.size) return discardStoredPlaces();
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify({ owner, places: Object.fromEntries(memory) }));
  } catch { /* Best effort: storage may be disabled or full. */ }
}

export function readReadingPlace(key: string): SavedReadingPlace | undefined {
  if (!key) return undefined;
  syncScope();
  return memory.get(key);
}

export function saveReadingPlace(key: string, place: SavedReadingPlace, viewScope?: string | null, page?: FeedCache): void {
  if (!key || !Number.isFinite(place.gap) || place.gap < 0) return;
  syncScope();
  // A tab can still display the previous account while another tab replaces its credentials.
  if (viewScope !== undefined && viewScope !== activeScope) return;
  if (page && conversationDeleted(page.machineID, page.sessionID)) return;
  if (page) lastWindow = activeScope && place.line && page.items.length <= FEED_CACHE_MAX_ITEMS ? page : undefined;
  memory.delete(key);
  remember(key, place);
  while (memory.size > MAX_ENTRIES) memory.delete(memory.keys().next().value!);
  flush();
}

export function clearReadingPlace(key: string, viewScope?: string | null): void {
  if (!key) return;
  syncScope();
  if (viewScope !== undefined && viewScope !== activeScope) return;
  if (lastWindow && key === `${lastWindow.machineID}/${lastWindow.sessionID}`) lastWindow = undefined;
  if (!memory.delete(key)) return;
  flush();
}

export function clearReadingPlaces(): void {
  memory.clear();
  lastWindow = undefined;
  activeScope = undefined;
  owner = null;
  discardStoredPlaces();
}

onConversationDeleted((mid, sid) => clearReadingPlace(`${mid}/${sid}`));
