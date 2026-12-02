// Keeps inline previews for recently sent images in memory (and bounded sessionStorage across reloads) so an
// optimistic bubble's thumbnails never vanish when a runtime or older node echoes the user's text without
// `<attached_images>` or `kind: "image"` blocks, or changes item ids across `:live:`/`:settled:` transitions.
// Once the transcript itself carries images or photos, the authoritative transcript wins.
import { CLOCK_SLACK_MS, sameWords } from "./echo";
import type { Segment } from "./turns";
import type { Item } from "./types";

const MAX_CHATS = 8;
const MAX_ENTRIES_PER_CHAT = 32;
const MAX_STORED_PER_CHAT = 8;
const MAX_IMAGE_DATA_CHARS = 1_500_000;
const STORAGE_KEY = "persona.sent-images.v1";
const TRANSIENT_ID_RE = /:(?:live:\d+:\d+|settled:\d+)(?=#|$)/;

interface TextImageEntry {
  clientMsgId: string;
  text: string;
  at: number;
  images: Item[];
}

interface ChatSentImages {
  byClientMsgId: Map<string, Item[]>;
  byItemId: Map<string, Item[]>;
  entries: TextImageEntry[];
}

interface StoredChat {
  key: string;
  byClientMsgId: [string, Item[]][];
  byItemId: [string, Item[]][];
  entries: TextImageEntry[];
}

const store = new Map<string, ChatSentImages>();
let loadedFromStorage = false;

function chatKey(mid: string, sid: string): string {
  return `${mid}\0${sid}`;
}

export function stableSentItemId(id: string): string {
  return id.replace(TRANSIENT_ID_RE, "");
}

function hydrateStorageOnce(): void {
  if (loadedFromStorage) return;
  loadedFromStorage = true;
  try {
    const raw = typeof sessionStorage !== "undefined" ? sessionStorage.getItem(STORAGE_KEY) : null;
    if (!raw) return;
    const parsed = JSON.parse(raw) as StoredChat[];
    if (!Array.isArray(parsed)) return;
    for (const row of parsed) {
      if (!row || typeof row.key !== "string") continue;
      store.set(row.key, {
        byClientMsgId: new Map(Array.isArray(row.byClientMsgId) ? row.byClientMsgId : []),
        byItemId: new Map(Array.isArray(row.byItemId) ? row.byItemId : []),
        entries: Array.isArray(row.entries) ? row.entries : [],
      });
    }
  } catch {
    // Ignore storage read/parse errors in private/restricted contexts.
  }
}

function trimImagesForStorage(images: Item[]): Item[] {
  return images.filter((i) => !i.image?.data || i.image.data.length <= MAX_IMAGE_DATA_CHARS);
}

function persistStorage(): void {
  try {
    if (typeof sessionStorage === "undefined") return;
    const rows: StoredChat[] = [];
    for (const [key, b] of store.entries()) {
      const entries = b.entries
        .slice(-MAX_STORED_PER_CHAT)
        .map((e) => ({ ...e, images: trimImagesForStorage(e.images) }))
        .filter((e) => e.images.length > 0);
      const byClientMsgId = [...b.byClientMsgId.entries()]
        .slice(-MAX_STORED_PER_CHAT)
        .map(([k, imgs]): [string, Item[]] => [k, trimImagesForStorage(imgs)])
        .filter(([, imgs]) => imgs.length > 0);
      const byItemId = [...b.byItemId.entries()]
        .slice(-MAX_STORED_PER_CHAT)
        .map(([k, imgs]): [string, Item[]] => [k, trimImagesForStorage(imgs)])
        .filter(([, imgs]) => imgs.length > 0);
      if (entries.length || byClientMsgId.length || byItemId.length) {
        rows.push({ key, byClientMsgId, byItemId, entries });
      }
    }
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify(rows.slice(-MAX_CHATS)));
  } catch {
    // Ignore quota errors; in-memory store still serves the live session.
  }
}

function bucketOf(mid: string, sid: string): ChatSentImages {
  hydrateStorageOnce();
  const key = chatKey(mid, sid);
  let bucket = store.get(key);
  if (bucket) {
    store.delete(key);
    store.set(key, bucket);
    return bucket;
  }
  if (store.size >= MAX_CHATS) store.delete(store.keys().next().value!);
  bucket = { byClientMsgId: new Map(), byItemId: new Map(), entries: [] };
  store.set(key, bucket);
  return bucket;
}

function putBounded(map: Map<string, Item[]>, key: string, value: Item[]) {
  if (map.has(key)) map.delete(key);
  else if (map.size >= MAX_ENTRIES_PER_CHAT) map.delete(map.keys().next().value!);
  map.set(key, value);
}

export function rememberSentImages(
  mid: string,
  sid: string,
  clientMsgId: string,
  images: Item[],
  text?: string,
  at?: number,
): void {
  if (!clientMsgId || !images.length) return;
  const bucket = bucketOf(mid, sid);
  putBounded(bucket.byClientMsgId, clientMsgId, images);
  if (text && text.trim()) {
    const idx = bucket.entries.findIndex((e) => e.clientMsgId === clientMsgId);
    const entry: TextImageEntry = { clientMsgId, text, at: at ?? Date.now(), images };
    if (idx >= 0) bucket.entries.splice(idx, 1);
    bucket.entries.push(entry);
    if (bucket.entries.length > MAX_ENTRIES_PER_CHAT) bucket.entries.shift();
  }
  persistStorage();
}

export function bindEchoedImages(mid: string, sid: string, clientMsgId: string, itemId: string): boolean {
  if (!clientMsgId || !itemId) return false;
  hydrateStorageOnce();
  const bucket = store.get(chatKey(mid, sid));
  const images = bucket?.byClientMsgId.get(clientMsgId);
  if (!images?.length) return false;
  const stableId = stableSentItemId(itemId);
  const sameExact = bucket!.byItemId.get(itemId) === images;
  const sameStable = bucket!.byItemId.get(stableId) === images;
  if (sameExact && sameStable) return false;
  putBounded(bucket!.byItemId, itemId, images);
  if (stableId !== itemId) putBounded(bucket!.byItemId, stableId, images);
  persistStorage();
  return true;
}

export function hydrateSentImages(segs: Segment[], mid: string, sid: string): Segment[] {
  hydrateStorageOnce();
  const bucket = store.get(chatKey(mid, sid));
  if (!bucket || (!bucket.byClientMsgId.size && !bucket.byItemId.size && !bucket.entries.length)) return segs;
  let changed = false;
  let boundNew = false;
  const usedEntries = new Set<string>();
  const next = segs.map((seg) => {
    const u = seg.user;
    if (!u || u.images.length > 0 || (u.photos && u.photos.length > 0)) return seg;
    const stableId = stableSentItemId(u.id);
    let saved = (u.client_msg_id ? bucket.byClientMsgId.get(u.client_msg_id) : undefined)
      ?? bucket.byItemId.get(u.id)
      ?? bucket.byItemId.get(stableId);
    if (!saved?.length && bucket.entries.length && !u.injected && u.text) {
      const uAt = u.ts ? Date.parse(u.ts) : NaN;
      for (let i = bucket.entries.length - 1; i >= 0; i--) {
        const entry = bucket.entries[i];
        if (usedEntries.has(entry.clientMsgId)) continue;
        if (!Number.isNaN(uAt) && Math.abs(uAt - entry.at) > CLOCK_SLACK_MS * 3) continue;
        if (sameWords(u.text, entry.text)) {
          saved = entry.images;
          usedEntries.add(entry.clientMsgId);
          putBounded(bucket.byItemId, stableId, entry.images);
          boundNew = true;
          break;
        }
      }
    }
    if (!saved?.length) return seg;
    changed = true;
    return { ...seg, user: { ...u, images: saved } };
  });
  if (boundNew) persistStorage();
  return changed ? next : segs;
}

export function resetSentImagesMemoryForTests(): void {
  store.clear();
  loadedFromStorage = false;
}

export function clearSentImagesForTests(): void {
  store.clear();
  loadedFromStorage = false;
  try {
    if (typeof sessionStorage !== "undefined") sessionStorage.removeItem(STORAGE_KEY);
  } catch {
    // ignore
  }
}
