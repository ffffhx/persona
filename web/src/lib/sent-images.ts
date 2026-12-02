// Keeps inline previews for recently sent images in memory and bounded sessionStorage across reloads so an
// optimistic bubble's thumbnails never vanish when a runtime or older node echoes text without `<attached_images>`
// or changes item ids across `:live:`/`:settled:` transitions. Authoritative transcript images/photos always win.
import { CLOCK_SLACK_MS, sameWords } from "./echo";
import type { ChatLine, Segment } from "./turns";
import type { Item } from "./types";

const MAX_CHATS = 8;
const MAX_ENTRIES = 32;
const MAX_STORED = 8;
const MAX_DATA = 1_500_000;
const KEY = "persona.sent-images.v1";
const LIVE_ID_RE = /:(?:live:\d+:\d+|settled:\d+)(?=#|$)/;

interface TextEntry { clientMsgId: string; text: string; at: number; images: Item[]; }
interface Bucket { byClientMsgId: Map<string, Item[]>; byItemId: Map<string, Item[]>; entries: TextEntry[]; }

const store = new Map<string, Bucket>();
let loaded = false;

const chatKey = (mid: string, sid: string) => `${mid}\0${sid}`;
const stableId = (id: string) => id.replace(LIVE_ID_RE, "");
const fit = (imgs: Item[]) => imgs.filter((i) => !i.image?.data || i.image.data.length <= MAX_DATA);

function loadOnce(): void {
  if (loaded) return;
  loaded = true;
  try {
    const parsed = JSON.parse(sessionStorage.getItem(KEY) || "null");
    if (!Array.isArray(parsed)) return;
    for (const r of parsed) {
      if (r && typeof r.k === "string") {
        store.set(r.k, { byClientMsgId: new Map(r.c || []), byItemId: new Map(r.i || []), entries: r.e || [] });
      }
    }
  } catch { /* ignore */ }
}

function persist(): void {
  try {
    const trim = (m: Map<string, Item[]>) =>
      [...m.entries()].slice(-MAX_STORED).map(([k, v]): [string, Item[]] => [k, fit(v)]).filter(([, v]) => v.length);
    const rows = [...store.entries()].slice(-MAX_CHATS).map(([k, b]) => ({
      k,
      c: trim(b.byClientMsgId),
      i: trim(b.byItemId),
      e: b.entries.slice(-MAX_STORED).map((x) => ({ ...x, images: fit(x.images) })).filter((x) => x.images.length),
    })).filter((r) => r.c.length || r.i.length || r.e.length);
    sessionStorage.setItem(KEY, JSON.stringify(rows));
  } catch { /* ignore */ }
}

function getBucket(mid: string, sid: string, create = false): Bucket | undefined {
  loadOnce();
  const key = chatKey(mid, sid);
  let b = store.get(key);
  if (b) {
    if (create) { store.delete(key); store.set(key, b); }
    return b;
  }
  if (!create) return undefined;
  if (store.size >= MAX_CHATS) store.delete(store.keys().next().value!);
  b = { byClientMsgId: new Map(), byItemId: new Map(), entries: [] };
  store.set(key, b);
  return b;
}

function put(m: Map<string, Item[]>, k: string, v: Item[]) {
  if (m.has(k)) m.delete(k);
  else if (m.size >= MAX_ENTRIES) m.delete(m.keys().next().value!);
  m.set(k, v);
}

export function rememberSentImages(mid: string, sid: string, clientMsgId: string, images: Item[], text?: string, at?: number): void {
  if (!clientMsgId || !images.length) return;
  const b = getBucket(mid, sid, true)!;
  put(b.byClientMsgId, clientMsgId, images);
  if (text?.trim()) {
    const idx = b.entries.findIndex((e) => e.clientMsgId === clientMsgId);
    if (idx >= 0) b.entries.splice(idx, 1);
    b.entries.push({ clientMsgId, text, at: at ?? Date.now(), images });
    if (b.entries.length > MAX_ENTRIES) b.entries.shift();
  }
  persist();
}

export function bindEchoedImages(mid: string, sid: string, clientMsgId: string, itemId: string): boolean {
  if (!clientMsgId || !itemId) return false;
  const b = getBucket(mid, sid);
  const images = b?.byClientMsgId.get(clientMsgId);
  if (!images?.length) return false;
  const sid0 = stableId(itemId);
  if (b!.byItemId.get(itemId) === images && b!.byItemId.get(sid0) === images) return false;
  put(b!.byItemId, itemId, images);
  if (sid0 !== itemId) put(b!.byItemId, sid0, images);
  persist();
  return true;
}

function hydrateSeg(seg: Segment, b: Bucket, used: Set<string>, onBind: () => void): Segment {
  const u = seg.user;
  if (!u || u.images.length > 0 || u.photos?.length) return seg;
  const sid0 = stableId(u.id);
  let saved = (u.client_msg_id ? b.byClientMsgId.get(u.client_msg_id) : undefined) ?? b.byItemId.get(u.id) ?? b.byItemId.get(sid0);
  if (!saved?.length && b.entries.length && !u.injected && u.text) {
    const uAt = u.ts ? Date.parse(u.ts) : NaN;
    for (let i = b.entries.length - 1; i >= 0; i--) {
      const e = b.entries[i];
      if (used.has(e.clientMsgId) || (!Number.isNaN(uAt) && Math.abs(uAt - e.at) > CLOCK_SLACK_MS * 3)) continue;
      if (sameWords(u.text, e.text)) {
        saved = e.images;
        used.add(e.clientMsgId);
        put(b.byItemId, sid0, e.images);
        onBind();
        break;
      }
    }
  }
  return saved?.length ? { ...seg, user: { ...u, images: saved } } : seg;
}

export function hydrateSentImages(segs: Segment[], mid: string, sid: string): Segment[] {
  const b = getBucket(mid, sid);
  if (!b || (!b.byClientMsgId.size && !b.byItemId.size && !b.entries.length)) return segs;
  let changed = false, bound = false;
  const used = new Set<string>();
  const next = segs.map((s) => {
    const h = hydrateSeg(s, b, used, () => { bound = true; });
    if (h !== s) changed = true;
    return h;
  });
  if (bound) persist();
  return changed ? next : segs;
}

export function hydrateSentImageLines(lines: ChatLine[], mid: string, sid: string): ChatLine[] {
  const b = getBucket(mid, sid);
  if (!b || (!b.byClientMsgId.size && !b.byItemId.size && !b.entries.length)) return lines;
  let bound = false;
  const used = new Set<string>();
  const walk = (list: ChatLine[]): ChatLine[] => {
    let dirty = false;
    const out = list.map((l) => {
      if (l.kind === "segment") {
        const seg = hydrateSeg(l.seg, b, used, () => { bound = true; });
        if (seg === l.seg) return l;
        dirty = true;
        return { ...l, seg };
      }
      if (l.kind === "supervision") {
        const inner = walk(l.lines);
        if (inner === l.lines) return l;
        dirty = true;
        return { ...l, lines: inner };
      }
      return l;
    });
    return dirty ? out : list;
  };
  const next = walk(lines);
  if (bound) persist();
  return next;
}

export function resetSentImagesMemoryForTests(): void {
  store.clear();
  loaded = false;
}

export function clearSentImagesForTests(): void {
  store.clear();
  loaded = false;
  try { sessionStorage.removeItem(KEY); } catch { /* ignore */ }
}
