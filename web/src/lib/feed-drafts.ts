// Outgoing message draft helpers (media preview URLs, attachment/mention parsers, and draft actions).
// Kept out of feed.ts so first-screen bundles only pay for these once lazy MessageDraft.tsx loads.
import { enc } from "./api";
import { withToken } from "./media-url";
import { withManager } from "./manager-choice";
import { feedItemManager, field, type FeedItem } from "./feed";

export { dismissMessage, draftPlaceholder, sendMessage, undoDismissMessage } from "./feed-actions";

export interface MessageMention {
  id?: string;
  name?: string;
}

export interface DraftImageMeta {
  id?: string;
  name: string;
  mime?: string;
  size?: number;
  width?: number;
  height?: number;
  src: string;
}

/** Hub API preview path for one staged image attached to an outgoing draft card (signed via useSignedURLs before render). */
export function draftMediaURL(card: FeedItem, index: number): string {
  const owner = feedItemManager(card);
  return withToken(withManager(`/api/v1/assistant/feed/${enc(card.id)}/media/${index}`, owner)) ?? "";
}

/** Extracts staged image metadata (PNG/JPEG/GIF/WebP/BMP) from an outgoing draft card body. */
export function draftImages(it: FeedItem): DraftImageMeta[] {
  const raw = it.body?.images;
  const out: DraftImageMeta[] = [];
  if (Array.isArray(raw)) {
    raw.forEach((entry, idx) => {
      if (!entry || typeof entry !== "object") return;
      const o = entry as Record<string, unknown>;
      const path = typeof o.path === "string" ? o.path.trim() : "";
      const name = typeof o.name === "string" && o.name.trim()
        ? o.name.trim()
        : path.split("/").pop() || `image-${idx + 1}`;
      out.push({
        id: typeof o.id === "string" ? o.id : undefined,
        name,
        mime: typeof o.mime === "string" ? o.mime : undefined,
        size: typeof o.size === "number" && Number.isFinite(o.size) ? o.size : undefined,
        width: typeof o.width === "number" && o.width > 0 ? o.width : undefined,
        height: typeof o.height === "number" && o.height > 0 ? o.height : undefined,
        src: draftMediaURL(it, idx),
      });
    });
  }
  if (out.length === 0) {
    const legacy = field(it, "image")?.trim();
    if (legacy) {
      out.push({
        name: legacy.split("/").pop() || "image",
        src: draftMediaURL(it, 0),
      });
    }
  }
  return out;
}

/** Parses normalized @mentions from an outgoing draft card body. */
export function draftMentions(it: FeedItem): MessageMention[] {
  const raw = it.body?.mentions;
  if (!Array.isArray(raw)) return [];
  const out: MessageMention[] = [];
  for (const entry of raw) {
    if (typeof entry === "string") {
      const name = entry.trim().replace(/^@+/, "");
      if (name) out.push({ name });
      continue;
    }
    if (!entry || typeof entry !== "object") continue;
    const o = entry as Record<string, unknown>;
    const id = typeof o.id === "string" ? o.id.trim() : typeof o.user_id === "string" ? o.user_id.trim() : "";
    const name = typeof o.name === "string" ? o.name.trim().replace(/^@+/, "") : "";
    if (id || name) out.push({ id: id || undefined, name: name || undefined });
  }
  return out;
}

export function humanImageSize(size?: number): string | undefined {
  if (!size || size <= 0) return undefined;
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
  return `${(size / (1024 * 1024)).toFixed(1)} MB`;
}
