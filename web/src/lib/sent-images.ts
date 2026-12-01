// Keeps inline previews for recently sent images in memory so an optimistic bubble's thumbnails never vanish if a
// runtime or older node echoes the user's text without `<attached_images>` or `kind: "image"` blocks. Once the
// transcript itself carries images or photos, the authoritative transcript wins.
import type { Segment } from "./turns";
import type { Item } from "./types";

const MAX_CHATS = 8;
const MAX_ENTRIES_PER_CHAT = 32;

interface ChatSentImages {
  byClientMsgId: Map<string, Item[]>;
  byItemId: Map<string, Item[]>;
}

const store = new Map<string, ChatSentImages>();

function chatKey(mid: string, sid: string): string {
  return `${mid}\0${sid}`;
}

function bucketOf(mid: string, sid: string): ChatSentImages {
  const key = chatKey(mid, sid);
  let bucket = store.get(key);
  if (bucket) {
    store.delete(key);
    store.set(key, bucket);
    return bucket;
  }
  if (store.size >= MAX_CHATS) store.delete(store.keys().next().value!);
  bucket = { byClientMsgId: new Map(), byItemId: new Map() };
  store.set(key, bucket);
  return bucket;
}

function putBounded(map: Map<string, Item[]>, key: string, value: Item[]) {
  if (map.has(key)) map.delete(key);
  else if (map.size >= MAX_ENTRIES_PER_CHAT) map.delete(map.keys().next().value!);
  map.set(key, value);
}

export function rememberSentImages(mid: string, sid: string, clientMsgId: string, images: Item[]): void {
  if (!clientMsgId || !images.length) return;
  const bucket = bucketOf(mid, sid);
  putBounded(bucket.byClientMsgId, clientMsgId, images);
}

export function bindEchoedImages(mid: string, sid: string, clientMsgId: string, itemId: string): boolean {
  if (!clientMsgId || !itemId) return false;
  const bucket = store.get(chatKey(mid, sid));
  const images = bucket?.byClientMsgId.get(clientMsgId);
  if (!images?.length) return false;
  if (bucket!.byItemId.get(itemId) === images) return false;
  putBounded(bucket!.byItemId, itemId, images);
  return true;
}

export function hydrateSentImages(segs: Segment[], mid: string, sid: string): Segment[] {
  const bucket = store.get(chatKey(mid, sid));
  if (!bucket || (!bucket.byClientMsgId.size && !bucket.byItemId.size)) return segs;
  let changed = false;
  const next = segs.map((seg) => {
    const u = seg.user;
    if (!u || u.images.length > 0 || (u.photos && u.photos.length > 0)) return seg;
    const saved = (u.client_msg_id ? bucket.byClientMsgId.get(u.client_msg_id) : undefined) ?? bucket.byItemId.get(u.id);
    if (!saved?.length) return seg;
    changed = true;
    return { ...seg, user: { ...u, images: saved } };
  });
  return changed ? next : segs;
}

export function clearSentImagesForTests(): void {
  store.clear();
}
