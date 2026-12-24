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
  sha256?: string;
  src: string;
}

export interface DraftFileMeta {
  id?: string;
  name: string;
  mime?: string;
  size?: number;
  sha256?: string;
  kind: "video" | "file";
  src: string;
  downloadSrc: string;
}

const VIDEO_EXT_RE = /\.(mp4|m4v|webm|mov)$/i;

export function isDraftVideoFile(name: string, mime?: string, kind?: string): boolean {
  if (kind === "video") return true;
  if (mime && mime.toLowerCase().startsWith("video/")) return true;
  return VIDEO_EXT_RE.test(name.trim());
}

/** Hub API preview path for one staged image attached to an outgoing draft card (signed via useSignedURLs before render). */
export function draftMediaURL(card: FeedItem, index: number): string {
  const owner = feedItemManager(card);
  return withToken(withManager(`/api/v1/assistant/feed/${enc(card.id)}/media/${index}`, owner)) ?? "";
}

/** Hub API preview/download path for one staged file or video attached to an outgoing draft card. */
export function draftFileURL(card: FeedItem, index: number, download = false): string {
  const owner = feedItemManager(card);
  const suffix = download ? "?download=1" : "";
  return withToken(withManager(`/api/v1/assistant/feed/${enc(card.id)}/file/${index}${suffix}`, owner)) ?? "";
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
        sha256: typeof o.sha256 === "string" ? o.sha256 : undefined,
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

/** Extracts staged file & video metadata (.mp4/.webm/.mov and ordinary files up to 30 MB) from an outgoing draft card body. */
export function draftFiles(it: FeedItem): DraftFileMeta[] {
  const raw = it.body?.files;
  const out: DraftFileMeta[] = [];
  if (Array.isArray(raw)) {
    raw.forEach((entry, idx) => {
      if (!entry || typeof entry !== "object") return;
      const o = entry as Record<string, unknown>;
      const path = typeof o.path === "string" ? o.path.trim() : "";
      const name = typeof o.name === "string" && o.name.trim()
        ? o.name.trim()
        : path.split("/").pop() || `file-${idx + 1}`;
      const mime = typeof o.mime === "string" ? o.mime : undefined;
      const rawKind = typeof o.kind === "string" ? o.kind : undefined;
      const kind: "video" | "file" = isDraftVideoFile(name, mime, rawKind) ? "video" : "file";
      out.push({
        id: typeof o.id === "string" ? o.id : undefined,
        name,
        mime,
        size: typeof o.size === "number" && Number.isFinite(o.size) ? o.size : undefined,
        sha256: typeof o.sha256 === "string" ? o.sha256 : undefined,
        kind,
        src: draftFileURL(it, idx, false),
        downloadSrc: draftFileURL(it, idx, true),
      });
    });
  }
  if (out.length === 0) {
    const legacy = field(it, "file")?.trim();
    if (legacy) {
      const name = legacy.split("/").pop() || "file";
      out.push({
        name,
        kind: isDraftVideoFile(name) ? "video" : "file",
        src: draftFileURL(it, 0, false),
        downloadSrc: draftFileURL(it, 0, true),
      });
    }
  }
  return out;
}

/** Returns an uppercase short file type badge (e.g. "PDF", "ZIP", "MP4") for attachment chips. */
export function draftFileTypeBadge(name: string, mime?: string): string {
  const base = name.trim();
  const dot = base.lastIndexOf(".");
  if (dot > 0 && dot < base.length - 1) {
    const ext = base.slice(dot + 1).replace(/[^a-z0-9]/gi, "").toUpperCase();
    if (ext && ext.length <= 6) return ext;
  }
  if (mime) {
    const sub = mime.split("/")[1]?.split(";")[0]?.replace(/[^a-z0-9]/gi, "").toUpperCase();
    if (sub && sub !== "OCTETSTREAM" && sub.length <= 6) return sub;
  }
  return "FILE";
}

/** Returns withdrawal metadata when an outgoing draft was withdrawn or superseded by the assistant. */
export function cardWithdrawn(it: FeedItem): { at: string; reason?: string; supersededBy?: string } | undefined {
  const at = field(it, "withdrawn_at");
  if (!at || field(it, "sent_at")) return undefined;
  return {
    at,
    reason: field(it, "withdrawn_reason")?.trim() || undefined,
    supersededBy: field(it, "superseded_by")?.trim() || undefined,
  };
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
