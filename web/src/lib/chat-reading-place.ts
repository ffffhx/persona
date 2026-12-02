// Remembers each conversation's unpinned reading position across conversation switches and same-tab reloads.
// Partitioned by hub + credential fingerprint (including credentialEpoch) so another tab switching accounts or
// re-pairing never reads a previous identity's keys, lines, or positions.
// Cleared whenever the reader returns to the bottom (JumpPill / own send / retry), deletes the conversation, or signs out.
import { onConversationDeleted } from "./conversation-deleted";
import { FEED_CACHE_MAX_ITEMS, feedCacheScope, scopedKey, type FeedCache } from "./feed-cache";

export interface SavedReadingPlace {
  /** First visible [data-line] id, when measurable in the DOM. */
  line?: string;
  /** Offset of that line's top under the scroller's top (px). */
  offset: number;
  /** Distance from bottom (scrollHeight - scrollTop - clientHeight, px) as a fallback when no line matches. */
  gap: number;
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

function readStorage(): Record<string, SavedReadingPlace> {
  try {
    if (typeof sessionStorage === "undefined") return {};
    const raw = sessionStorage.getItem(STORAGE_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    // Legacy entries had no owner. Only hydrate positions saved for this exact hub and sign-in.
    if (!owner || parsed?.owner !== owner) {
      discardStoredPlaces();
      return {};
    }
    if (!parsed.places || typeof parsed.places !== "object" || Array.isArray(parsed.places)) return {};
    const out: Record<string, SavedReadingPlace> = {};
    for (const [k, v] of Object.entries(parsed.places as Record<string, unknown>)) {
      if (!v || typeof v !== "object") continue;
      const o = v as Record<string, unknown>;
      const gap = typeof o.gap === "number" && Number.isFinite(o.gap) && o.gap >= 0 ? o.gap : undefined;
      const offset = typeof o.offset === "number" && Number.isFinite(o.offset) ? o.offset : 0;
      const line = typeof o.line === "string" && o.line ? o.line : undefined;
      if (gap !== undefined) out[k] = { ...(line ? { line } : {}), offset, gap };
    }
    return out;
  } catch {
    return {};
  }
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
  for (const [k, v] of Object.entries(readStorage())) memory.set(k, v);
}

function flush() {
  try {
    if (typeof sessionStorage === "undefined") return;
    if (!owner) return;
    if (memory.size === 0) {
      sessionStorage.removeItem(STORAGE_KEY);
      return;
    }
    const obj: Record<string, SavedReadingPlace> = {};
    for (const [k, v] of memory) obj[k] = v;
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify({ owner, places: obj }));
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
  if (page) lastWindow = activeScope && place.line && page.items.length <= FEED_CACHE_MAX_ITEMS ? page : undefined;
  memory.delete(key);
  memory.set(key, { ...(place.line ? { line: place.line } : {}), offset: Number.isFinite(place.offset) ? place.offset : 0, gap: place.gap });
  while (memory.size > MAX_ENTRIES) {
    const oldest = memory.keys().next().value;
    if (oldest === undefined) break;
    memory.delete(oldest);
  }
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
