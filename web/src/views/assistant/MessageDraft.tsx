import { Suspense, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { errorText } from "../../lib/api";
import { cardDismissed, cardFiled, cardSent, field, isOutgoingDraft, later, useFeed, type FeedItem } from "../../lib/feed";
import { dismissMessage, draftMediaURL, draftPlaceholder, sendMessage, undoDismissMessage } from "../../lib/feed-drafts";
import { lazyPage } from "../../lib/lazy-page";
import { TODO_STATUS_INFO } from "../../lib/todos";
import { clock } from "../../lib/format";
import { Button, cx, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import type { ComponentType } from "react";
import type { Todo, TodoStatus } from "../../lib/todos";
import type { Session } from "../../lib/types";
import type { ViewerImage } from "../chat/ImageViewer";

const LazyImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));

/** Comfortably shows 3–4 lines (~4 × 22px + 8px vertical padding) before growing with content. */
export const DRAFT_TEXTAREA_MIN_HEIGHT = 96;
/** Caps auto-growth (~14 lines) so long drafts scroll internally without pushing card actions out of view. */
export const DRAFT_TEXTAREA_MAX_HEIGHT = 320;
const DRAFT_TEXTAREA_MAX_CSS = `min(${DRAFT_TEXTAREA_MAX_HEIGHT}px, calc(var(--kb-h, 100dvh) * 0.4))`;

const useIsomorphicLayoutEffect = typeof window !== "undefined" ? useLayoutEffect : useEffect;

function syncDraftTextareaHeight(el: HTMLTextAreaElement) {
  // Hold the wrapper's current height during the 0px measurement pass so neither the
  // tray scroller nor the chat scroller above jumps or re-clamps its scroll position.
  const holder = el.parentElement;
  const heldMinHeight = holder?.style.minHeight ?? "";
  const holderHeight = holder?.getBoundingClientRect().height ?? 0;
  if (holder && holderHeight > 0) holder.style.minHeight = `${holderHeight}px`;

  const computedMax = parseFloat(getComputedStyle(el).maxHeight);
  const maxHeight = Number.isFinite(computedMax) && computedMax > 0
    ? Math.min(DRAFT_TEXTAREA_MAX_HEIGHT, computedMax)
    : DRAFT_TEXTAREA_MAX_HEIGHT;

  el.style.height = "0px";
  const contentHeight = el.scrollHeight;
  const targetHeight = Math.min(maxHeight, Math.max(DRAFT_TEXTAREA_MIN_HEIGHT, contentHeight));
  el.style.height = `${targetHeight}px`;
  el.style.overflowY = contentHeight > maxHeight ? "auto" : "hidden";

  if (holder) holder.style.minHeight = heldMinHeight;
}

interface MessageMention {
  id?: string;
  name?: string;
}

interface DraftImageMeta {
  id?: string;
  name: string;
  mime?: string;
  size?: number;
  width?: number;
  height?: number;
  src: string;
}

function draftImages(it: FeedItem): DraftImageMeta[] {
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

function humanImageSize(size?: number): string | undefined {
  if (!size || size <= 0) return undefined;
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
  return `${(size / (1024 * 1024)).toFixed(1)} MB`;
}

function draftMentions(it: FeedItem): MessageMention[] {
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
    if (id || name) out.push({ ...(id ? { id } : {}), ...(name ? { name } : {}) });
  }
  return out;
}

export interface DraftTaskHelpers {
  useTodo: (id: string | undefined) => Todo | undefined;
  useTaskNow: (todo: Todo | undefined) => { status: TodoStatus; lead?: Session } | undefined;
  progressOf: (lead: Session | undefined) => { text: string; for?: string } | null;
  TaskMark: ComponentType<{ status: TodoStatus }>;
  openTask: (id: string) => void;
}

function sourceLabel(item: FeedItem): string | undefined {
  const src = (field(item, "source") ?? "").toLowerCase();
  if (src === "larkx" || src === "lark" || src === "feishu") return t("assistant-task-actions.source_lark");
  if (src === "mail") return t("assistant-task-actions.source_mail");
  return field(item, "account") || field(item, "source");
}

// Loaded only when a draft/history card is opened, not by the collapsed first-screen tray.
export default function MessageDraft({ item, tasks }: { item: FeedItem; tasks: DraftTaskHelpers }) {
  const { useTodo, useTaskNow, progressOf, TaskMark, openTask } = tasks;
  const todo = useTodo(field(item, "todo_id"));
  const now = useTaskNow(todo);
  const outgoing = isOutgoingDraft(item);
  const sent = cardSent(item);
  // handled without a reply from here: nothing left to edit or send
  const filed = cardFiled(item);
  const dismissed = cardDismissed(item);
  const resolved = !!(sent || filed || dismissed);
  const feedBusy = useFeed((s) => !!s.busy[item.id]);
  const [acting, setActing] = useState<"send" | "dismiss" | null>(null);
  const busy = feedBusy || acting !== null;
  const [text, setText] = useState<string | null>(null);
  const [previewIdx, setPreviewIdx] = useState<number | null>(null);
  const [brokenImages, setBrokenImages] = useState<Record<number, boolean>>({});
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const headingId = useId();
  const draft = text ?? field(item, "draft") ?? "";
  const blank = resolved ? undefined : draftPlaceholder(draft);

  useIsomorphicLayoutEffect(() => {
    if (resolved) return;
    const el = textareaRef.current;
    if (el) syncDraftTextareaHeight(el);
  }, [draft, resolved]);

  useEffect(() => {
    if (resolved) return;
    const el = textareaRef.current;
    if (!el) return;
    let lastWidth = el.clientWidth;
    const sync = () => {
      const node = textareaRef.current;
      if (node) syncDraftTextareaHeight(node);
    };
    const ro = typeof ResizeObserver !== "undefined"
      ? new ResizeObserver(() => {
          const node = textareaRef.current;
          if (!node || node.clientWidth === lastWidth) return;
          lastWidth = node.clientWidth;
          syncDraftTextareaHeight(node);
        })
      : null;
    ro?.observe(el);
    window.addEventListener("resize", sync);
    window.visualViewport?.addEventListener("resize", sync);
    return () => {
      ro?.disconnect();
      window.removeEventListener("resize", sync);
      window.visualViewport?.removeEventListener("resize", sync);
    };
  }, [resolved]);
  const mentions = draftMentions(item);
  const images = draftImages(item);
  const viewerImages: ViewerImage[] = images.map((img, idx) => ({
    id: img.id || `${item.id}:${idx}`,
    src: img.src,
    mime: img.mime,
    label: img.name,
    name: img.name,
  }));
  const quoteText = field(item, "text")?.trim();
  const note = field(item, "note")?.trim();
  const chat = field(item, "chat") || field(item, "chat_id");
  const sender = field(item, "sender");
  const replyTo = field(item, "reply_to");
  const headerText = outgoing
    ? [sourceLabel(item), sender, chat].filter((v, i, arr) => Boolean(v) && arr.indexOf(v) === i).join(" · ")
    : [sender, chat].filter(Boolean).join(" · ");
  const dismiss = async () => {
    if (busy) return;
    setActing("dismiss");
    try {
      const receipt = await dismissMessage(item);
      if (!receipt) return;
      toast(t(outgoing ? "assistant-task-actions.discarded_not_sent" : "assistant-task-actions.dismissed_not_sent"), "ok", {
        label: t("assistant-task-actions.undo_dismiss"),
        run: () => {
          void undoDismissMessage(item, receipt).then(
            (restored) => restored && toast(t("assistant-task-actions.dismiss_undone"), "ok"),
            (e) => toast(t("assistant-task-actions.undo_dismiss_failed", { error: errorText(e) }), "error"),
          );
        },
      });
    } catch (e) {
      toast(t("assistant-task-actions.dismiss_failed", { error: errorText(e) }), "error");
    } finally {
      setActing(null);
    }
  };
  const send = async () => {
    if (busy) return;
    setActing("send");
    try {
      if (await sendMessage(item, draft)) toast(t(outgoing ? "assistant-task-actions.outgoing_sent_done" : "assistant-task-actions.sent_done"), "ok");
    } catch (e) {
      toast(t("assistant-task-actions.send_failed", { error: errorText(e) }), "error");
    } finally {
      setActing(null);
    }
  };
  const status = now?.status;
  const draftHeading = sent
    ? t(outgoing ? "assistant-task-actions.sent_as_you" : "assistant-task-actions.replied_as_you")
    : dismissed
      ? t(outgoing ? "assistant-task-actions.discard_draft" : "assistant-task-actions.dismiss_draft")
      : filed
        ? t("assistant-task-actions.filed_title")
        : t(outgoing ? "assistant-task-actions.outgoing_draft_title" : "assistant-task-actions.draft_from_progress");
  return (
    <div className="flex flex-col gap-2.5 rounded-card bg-surface p-4 shadow-card" data-testid="message-card" data-outgoing-draft={outgoing ? "true" : undefined}>
      <div className="flex min-w-0 items-center gap-1.5 text-[12px] font-medium text-ink-2">
        <Icon name={field(item, "source") === "mail" ? "mail" : "chat"} size={13} className="shrink-0 text-accent" />
        <span className="min-w-0 truncate">{headerText}</span>
        {replyTo && (
          <span className="ml-auto shrink-0 rounded-full bg-field px-2 py-0.5 text-[11px] text-ink-2" data-testid="draft-reply-to">
            {t("assistant-task-actions.reply_in_thread")}
          </span>
        )}
      </div>
      {mentions.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5" data-testid="draft-mentions">
          {mentions.map((m, idx) => (
            <span
              key={`${m.id ?? ""}:${m.name ?? ""}:${idx}`}
              data-testid="draft-mention"
              className="inline-flex items-center rounded-full bg-accent-tint px-2 py-0.5 text-[11.5px] font-medium text-accent"
            >
              @{m.name || m.id}
            </span>
          ))}
        </div>
      )}
      {quoteText && <div className="border-l-[3px] border-accent pl-3 text-[14.5px]">{quoteText}</div>}
      {todo && status && (
        <button type="button" onClick={() => openTask(todo.id)} className="flex items-center gap-2 rounded-control bg-field px-3 py-2 text-left text-[12.5px] hover:bg-hover">
          <TaskMark status={status} />
          <span className="font-semibold">{todo.title}</span>
          <span className="min-w-0 flex-1 truncate text-ink-2">{progressOf(now?.lead)?.text || TODO_STATUS_INFO[status].label}</span>
          <Icon name="chevronRight" size={13} className="text-ink-3" />
        </button>
      )}
      {note && !resolved && (
        <div
          data-testid="draft-note"
          className="max-h-48 overflow-y-auto whitespace-pre-wrap rounded-control border-l-[3px] border-line-strong bg-field px-3 py-2 text-[12.5px] leading-[19px] text-ink-2 [overflow-wrap:anywhere]"
        >
          {note}
        </div>
      )}
      {/* handled elsewhere: no longer a draft waiting on you, so not drawn like one (#5095) */}
      <div className={cx("flex flex-col gap-1 rounded-control p-3", sent ? "bg-green-tint" : filed || dismissed ? "bg-field" : "bg-accent-tint")}>
        <span id={headingId} className={cx("flex items-center gap-1 text-[12px] font-semibold", sent ? "text-green" : filed || dismissed ? "text-ink-2" : "text-accent")}>
          <Icon name={sent ? "check" : filed || dismissed ? "archive" : "pencil"} size={12} />
          {draftHeading}
          {sent && <span className="ml-auto font-normal text-ink-3">{clock(sent.at)}</span>}
        </span>
        {!resolved ? (
          // Named by the visible heading above it; the global focus ring covers only buttons and links, so it draws its own.
          <textarea
            ref={textareaRef}
            value={draft}
            disabled={busy}
            onChange={(e) => setText(e.target.value)}
            aria-labelledby={headingId}
            rows={Math.min(12, Math.max(4, draft.split("\n").length))}
            style={{ minHeight: DRAFT_TEXTAREA_MIN_HEIGHT, maxHeight: DRAFT_TEXTAREA_MAX_CSS }}
            className="-mx-1.5 resize-none rounded-control bg-transparent px-1.5 py-1 text-[14.5px] leading-[22px] outline-none focus-visible:ring-2 focus-visible:ring-accent disabled:opacity-60 [@media(pointer:coarse)]:text-[16px] [@media(pointer:coarse)]:leading-[24px]"
          />
        ) : (
          <div className="whitespace-pre-line text-[14.5px]">{sent ? sent.text : draft}</div>
        )}
      </div>
      {images.length > 0 && (
        <div className="flex flex-wrap gap-2" data-testid="draft-images">
          {images.map((img, idx) => {
            const broken = !!brokenImages[idx];
            const meta = [
              img.width && img.height ? `${img.width}×${img.height}` : undefined,
              humanImageSize(img.size),
            ].filter(Boolean).join(" · ");
            return (
              <div key={img.id || `${idx}:${img.name}`} className="flex max-w-[200px] flex-col gap-1">
                <button
                  type="button"
                  data-testid="draft-image-thumb"
                  disabled={broken}
                  onClick={() => setPreviewIdx(idx)}
                  aria-label={t("assistant-task-actions.draft_image_preview", { name: img.name })}
                  className={cx(
                    "group relative overflow-hidden rounded-control border border-border bg-field text-left",
                    !broken && "cursor-zoom-in focus-visible:ring-2 focus-visible:ring-accent",
                  )}
                >
                  {broken ? (
                    <div className="flex h-24 w-36 flex-col items-center justify-center gap-1 px-2 text-center text-[11px] text-red" data-testid="draft-image-broken">
                      <Icon name="image" size={16} />
                      <span>{t("assistant-task-actions.draft_image_missing")}</span>
                    </div>
                  ) : (
                    <img
                      src={img.src}
                      alt={img.name}
                      loading="lazy"
                      onError={() => setBrokenImages((prev) => ({ ...prev, [idx]: true }))}
                      className="block h-24 w-auto max-w-[198px] object-cover transition-transform duration-150 group-hover:scale-[1.02]"
                    />
                  )}
                </button>
                <span className="truncate text-[11px] text-ink-2" title={meta ? `${img.name} (${meta})` : img.name}>
                  {img.name}{meta ? ` · ${meta}` : ""}
                </span>
              </div>
            );
          })}
        </div>
      )}
      {blank && <div className="text-[12px] text-red">{t("assistant-task-actions.draft_blank", { blank })}</div>}
      {filed && <div className="text-[12px] text-ink-2">{t("assistant-task-actions.filed_not_sent")}</div>}
      {dismissed && <div className="text-[12px] text-ink-2">{t(outgoing ? "assistant-task-actions.discarded_not_sent" : "assistant-task-actions.dismissed_not_sent")}</div>}
      {!resolved && (
        <div
          data-draft-actions
          className="sticky bottom-[var(--chat-sticky-bottom,0px)] z-[1] -mx-4 -mt-1 -mb-4 flex flex-wrap gap-2 rounded-b-card bg-surface px-4 pt-2 pb-4 sm:flex-nowrap"
        >
          <Button tone="accent" busy={acting === "send" || (feedBusy && acting !== "dismiss")} disabled={busy || !!blank || (!draft.trim() && images.length === 0)} onClick={send} className="min-h-11 flex-1">
            {t("assistant-task-actions.send")}
          </Button>
          {!outgoing && (
            <Button disabled={busy} onClick={() => later(item.id)} className="min-h-11">
              {t("assistant-task-actions.later")}
            </Button>
          )}
          <Button busy={acting === "dismiss"} disabled={busy} onClick={dismiss} className="min-h-11">
            {t(outgoing ? "assistant-task-actions.discard_draft" : "assistant-task-actions.dismiss_draft")}
          </Button>
        </div>
      )}
      {previewIdx !== null && viewerImages.length > 0 && (
        <Suspense fallback={null}>
          <LazyImageViewer images={viewerImages} start={previewIdx} onClose={() => setPreviewIdx(null)} />
        </Suspense>
      )}
    </div>
  );
}
