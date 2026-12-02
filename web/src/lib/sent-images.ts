// Keeps inline previews for recently sent images in memory and bounded sessionStorage across reloads so an
// optimistic bubble's thumbnails never vanish when a runtime or older node echoes text without `<attached_images>`
// or changes item ids across `:live:`/`:settled:` transitions. Authoritative transcript images/photos always win.
import { CLOCK_SLACK_MS, sameWords } from "./echo";
import type { ChatLine, Segment } from "./turns";
import type { Item } from "./types";

const MAX_CHATS = 8, MAX_ENTRIES = 32, MAX_STORED = 8, MAX_DATA = 1_500_000, KEY = "persona.sent-images.v1";
const LIVE_ID_RE = /:(?:live:\d+:\d+|settled:\d+)(?=#|$)/;

interface Entry { id: string; text: string; at: number; images: Item[]; }
interface Bucket { c: Map<string, Item[]>; i: Map<string, Item[]>; e: Entry[]; }

const store = new Map<string, Bucket>();
let loaded = false;

const ck = (m: string, s: string) => `${m}\0${s}`;
const sid0 = (id: string) => id.replace(LIVE_ID_RE, "");
const fit = (a: Item[]) => a.filter((x) => !x.image?.data || x.image.data.length <= MAX_DATA);

function load() {
  if (loaded) return;
  loaded = true;
  try {
    const p = JSON.parse(sessionStorage.getItem(KEY) || "null");
    if (Array.isArray(p)) for (const r of p) if (r && typeof r.k === "string") store.set(r.k, { c: new Map(r.c || []), i: new Map(r.i || []), e: r.e || [] });
  } catch { /* ignore */ }
}

function save() {
  try {
    const trim = (m: Map<string, Item[]>) => [...m.entries()].slice(-MAX_STORED).map(([k, v]): [string, Item[]] => [k, fit(v)]).filter(([, v]) => v.length);
    const rows = [...store.entries()].slice(-MAX_CHATS).map(([k, b]) => ({
      k, c: trim(b.c), i: trim(b.i), e: b.e.slice(-MAX_STORED).map((x) => ({ ...x, images: fit(x.images) })).filter((x) => x.images.length),
    })).filter((r) => r.c.length || r.i.length || r.e.length);
    sessionStorage.setItem(KEY, JSON.stringify(rows));
  } catch { /* ignore */ }
}

function bucket(m: string, s: string, mk = false): Bucket | undefined {
  load();
  const k = ck(m, s);
  let b = store.get(k);
  if (b) { if (mk) { store.delete(k); store.set(k, b); } return b; }
  if (!mk) return undefined;
  if (store.size >= MAX_CHATS) store.delete(store.keys().next().value!);
  b = { c: new Map(), i: new Map(), e: [] };
  store.set(k, b);
  return b;
}

function put(m: Map<string, Item[]>, k: string, v: Item[]) {
  if (m.has(k)) m.delete(k);
  else if (m.size >= MAX_ENTRIES) m.delete(m.keys().next().value!);
  m.set(k, v);
}

export function rememberSentImages(mid: string, sid: string, id: string, images: Item[], text?: string, at?: number): void {
  if (!id || !images.length) return;
  const b = bucket(mid, sid, true)!;
  put(b.c, id, images);
  if (text?.trim()) {
    const idx = b.e.findIndex((x) => x.id === id);
    if (idx >= 0) b.e.splice(idx, 1);
    b.e.push({ id, text, at: at ?? Date.now(), images });
    if (b.e.length > MAX_ENTRIES) b.e.shift();
  }
  save();
}

export function bindEchoedImages(mid: string, sid: string, id: string, itemId: string): boolean {
  if (!id || !itemId) return false;
  const b = bucket(mid, sid), images = b?.c.get(id);
  if (!images?.length) return false;
  const s0 = sid0(itemId);
  if (b!.i.get(itemId) === images && b!.i.get(s0) === images) return false;
  put(b!.i, itemId, images);
  if (s0 !== itemId) put(b!.i, s0, images);
  save();
  return true;
}

function hydrateSeg(seg: Segment, b: Bucket, used: Set<string>, onBind: () => void): Segment {
  const u = seg.user;
  if (!u || u.images.length > 0 || u.photos?.length) return seg;
  const s0 = sid0(u.id);
  let saved = (u.client_msg_id ? b.c.get(u.client_msg_id) : undefined) ?? b.i.get(u.id) ?? b.i.get(s0);
  if (!saved?.length && b.e.length && !u.injected && u.text) {
    const uAt = u.ts ? Date.parse(u.ts) : NaN;
    for (let j = b.e.length - 1; j >= 0; j--) {
      const x = b.e[j];
      if (used.has(x.id) || (!Number.isNaN(uAt) && Math.abs(uAt - x.at) > CLOCK_SLACK_MS * 3)) continue;
      if (sameWords(u.text, x.text)) {
        saved = x.images;
        used.add(x.id);
        put(b.i, s0, x.images);
        onBind();
        break;
      }
    }
  }
  return saved?.length ? { ...seg, user: { ...u, images: saved } } : seg;
}

function withBucket<T>(mid: string, sid: string, v: T, fn: (b: Bucket, used: Set<string>, mark: () => void) => T): T {
  const b = bucket(mid, sid);
  if (!b || (!b.c.size && !b.i.size && !b.e.length)) return v;
  let bound = false;
  const out = fn(b, new Set(), () => { bound = true; });
  if (bound) save();
  return out;
}

export function hydrateSentImages(segs: Segment[], mid: string, sid: string): Segment[] {
  return withBucket(mid, sid, segs, (b, used, mark) => {
    let dirty = false;
    const next = segs.map((s) => { const h = hydrateSeg(s, b, used, mark); if (h !== s) dirty = true; return h; });
    return dirty ? next : segs;
  });
}

export function hydrateSentImageLines(lines: ChatLine[], mid: string, sid: string): ChatLine[] {
  return withBucket(mid, sid, lines, (b, used, mark) => {
    const walk = (list: ChatLine[]): ChatLine[] => {
      let dirty = false;
      const out = list.map((l) => {
        if (l.kind === "segment") {
          const seg = hydrateSeg(l.seg, b, used, mark);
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
    return walk(lines);
  });
}

export function resetSentImagesMemoryForTests(): void { store.clear(); loaded = false; }

export function clearSentImagesForTests(): void {
  resetSentImagesMemoryForTests();
  try { sessionStorage.removeItem(KEY); } catch { /* ignore */ }
}
