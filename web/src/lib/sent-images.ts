// Keeps inline previews for recently sent images in memory and bounded sessionStorage across reloads so an
// optimistic bubble's thumbnails never vanish when a runtime or older node echoes text without `<attached_images>`
// or changes item ids across `:live:`/`:settled:` transitions. Authoritative transcript images/photos always win.
import { CLOCK_SLACK_MS, sameWords } from "./echo";
import type { ChatLine, Segment } from "./turns";
import type { Item } from "./types";

const KEY = "persona.sent-images.v1";
const LIVE_ID_RE = /:(?:live:\d+:\d+|settled:\d+)(?=#|$)/;

interface Entry { id: string; text: string; at: number; images: Item[]; }
interface Bucket { c: Map<string, Item[]>; i: Map<string, Item[]>; e: Entry[]; }

const store = new Map<string, Bucket>();
let loaded = false;

const sid0 = (id: string) => id.replace(LIVE_ID_RE, "");
const fit = (a: Item[]) => a.filter((x) => !x.image?.data || x.image.data.length <= 1_500_000);

function bucket(m: string, s: string, mk = false): Bucket | undefined {
  if (!loaded) {
    loaded = true;
    try {
      const p = JSON.parse(sessionStorage.getItem(KEY) || "null");
      if (Array.isArray(p)) for (const r of p) if (r?.k) store.set(r.k, { c: new Map(r.c), i: new Map(r.i), e: r.e || [] });
    } catch { /* ignore */ }
  }
  const k = `${m}\0${s}`;
  let b = store.get(k);
  if (b || !mk) return b;
  if (store.size >= 8) store.delete(store.keys().next().value!);
  store.set(k, (b = { c: new Map(), i: new Map(), e: [] }));
  return b;
}

function save() {
  try {
    const trim = (m: Map<string, Item[]>) => [...m].slice(-8).map(([k, v]): [string, Item[]] => [k, fit(v)]).filter(([, v]) => v.length);
    sessionStorage.setItem(KEY, JSON.stringify([...store].slice(-8).map(([k, b]) => ({
      k, c: trim(b.c), i: trim(b.i), e: b.e.slice(-8).map((x) => ({ ...x, images: fit(x.images) })).filter((x) => x.images.length),
    })).filter((r) => r.c.length || r.i.length || r.e.length)));
  } catch { /* ignore */ }
}

function put(m: Map<string, Item[]>, k: string, v: Item[]) {
  m.delete(k);
  if (m.size >= 32) m.delete(m.keys().next().value!);
  m.set(k, v);
}

export function rememberSentImages(mid: string, sid: string, id: string, images: Item[], text?: string, at?: number): void {
  if (!id || !images.length) return;
  const b = bucket(mid, sid, true)!;
  put(b.c, id, images);
  if (text?.trim()) {
    b.e = b.e.filter((x) => x.id !== id).slice(-31);
    b.e.push({ id, text, at: at ?? Date.now(), images });
  }
  save();
}

export function bindEchoedImages(mid: string, sid: string, id: string, itemId: string): boolean {
  const b = id && itemId ? bucket(mid, sid) : undefined, images = b?.c.get(id);
  if (!images?.length) return false;
  const s0 = sid0(itemId);
  if (b!.i.get(itemId) === images && b!.i.get(s0) === images) return false;
  put(b!.i, itemId, images);
  if (s0 !== itemId) put(b!.i, s0, images);
  save();
  return true;
}

function hydrateSeg(seg: Segment, b: Bucket, used: Set<string>, mark: () => void): Segment {
  const u = seg.user;
  if (!u || u.images.length || u.photos?.length) return seg;
  const s0 = sid0(u.id);
  let saved = (u.client_msg_id ? b.c.get(u.client_msg_id) : undefined) ?? b.i.get(u.id) ?? b.i.get(s0);
  if (!saved?.length && !u.injected && u.text) {
    const uAt = u.ts ? Date.parse(u.ts) : NaN;
    for (let j = b.e.length - 1; j >= 0; j--) {
      const x = b.e[j];
      if (!used.has(x.id) && (Number.isNaN(uAt) || Math.abs(uAt - x.at) <= CLOCK_SLACK_MS * 3) && sameWords(u.text, x.text)) {
        saved = x.images;
        used.add(x.id);
        put(b.i, s0, x.images);
        mark();
        break;
      }
    }
  }
  return saved?.length ? { ...seg, user: { ...u, images: saved } } : seg;
}

export function hydrateSentImages(segs: Segment[], mid: string, sid: string): Segment[] {
  const b = bucket(mid, sid);
  if (!b) return segs;
  let dirty = false, bound = false;
  const used = new Set<string>();
  const next = segs.map((s) => { const h = hydrateSeg(s, b, used, () => { bound = true; }); if (h !== s) dirty = true; return h; });
  if (bound) save();
  return dirty ? next : segs;
}

export function hydrateSentImageLines(lines: ChatLine[], mid: string, sid: string): ChatLine[] {
  const b = bucket(mid, sid);
  if (!b) return lines;
  let bound = false;
  const used = new Set<string>();
  const walk = (list: ChatLine[]): ChatLine[] => {
    let dirty = false;
    const out = list.map((l) => {
      if (l.kind === "segment") {
        const seg = hydrateSeg(l.seg, b, used, () => { bound = true; });
        if (seg !== l.seg) { dirty = true; return { ...l, seg }; }
      } else if (l.kind === "supervision") {
        const inner = walk(l.lines);
        if (inner !== l.lines) { dirty = true; return { ...l, lines: inner }; }
      }
      return l;
    });
    return dirty ? out : list;
  };
  const next = walk(lines);
  if (bound) save();
  return next;
}

export function resetSentImagesMemoryForTests(): void { store.clear(); loaded = false; }

export function clearSentImagesForTests(): void {
  resetSentImagesMemoryForTests();
  try { sessionStorage.removeItem(KEY); } catch { /* ignore */ }
}
