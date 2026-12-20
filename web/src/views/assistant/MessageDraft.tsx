import { Suspense, useEffect, useId, useMemo, useRef, useState } from "react";
import { ApiError } from "../../lib/api";
import { cardDismissed, cardFiled, cardSent, draftHeaders, feedItemManager, field, isOutgoingDraft, later, useFeed, type FeedItem } from "../../lib/feed";
import { dismissMessage, draftImages, draftMentions, draftPlaceholder, humanImageSize, sendMessage, undoDismissMessage } from "../../lib/feed-drafts";
import { useInbox } from "../../lib/inbox";
import { loadRoutedItem } from "../../lib/inbox-more";
import { lazyPage } from "../../lib/lazy-page";
import { MANAGER_HEADER, sameManager } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { statusWord, type WaitReason } from "../../lib/todo-wait-reason";
import { useSignedURLs } from "../../lib/url-sign";
import { uuid } from "../../lib/format";
import { Button, cx, IconButton, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { When } from "../../ui/When";
import { CardBlock, CardHead, CardQuestion } from "../../ui/CardHead";
import { ReplyDraftEditor } from "../../ui/ReplyDraftEditor";
import type { MenuItem } from "../../ui/menu-model";
import { cardOffer } from "../../lib/card-actions";
import { t } from "../../i18n";
import type { ComponentType } from "react";
import type { Todo, TodoStatus } from "../../lib/todos";
import type { Session } from "../../lib/types";
import type { ViewerImage } from "../chat/ImageViewer";
import { OutboundSenderPicker, useOutboundSenderSelection, useOutboundToneAdapt } from "../chat/outbound-sender";
import { invalidateInboxSenders, isEligibleInboxSenderItem, isEligibleSenderSource, isSenderInvalidationCode, useInboxSenders } from "../inbox/outbound-senders";

const LazyImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));
const EMPTY_URLS: readonly string[] = [];

export interface DraftTaskHelpers {
  useTodo: (id: string | undefined) => Todo | undefined;
  useTaskNow: (todo: Todo | undefined) => { status: TodoStatus; lead?: Session; wait?: WaitReason } | undefined;
  progressOf: (lead: Session | undefined) => { text: string; for?: string } | null;
  TaskMark: ComponentType<{ status: TodoStatus }>;
  openTask: (id: string) => void;
}

function sourceDisplayLabel(source: string | undefined): string | undefined {
  switch ((source ?? "").toLowerCase()) {
    case "larkx":
    case "lark":
    case "feishu":
      return t("assistant-task-actions.source_lark");
    case "mail":
      return t("assistant-task-actions.source_mail");
    default:
      return source || undefined;
  }
}

// Loaded only when a draft/history card is opened, not by the collapsed first-screen tray.
export default function MessageDraft({ item, tasks }: { item: FeedItem; tasks: DraftTaskHelpers }) {
  const menu = useMenu();
  const { useTodo, useTaskNow, progressOf, TaskMark, openTask } = tasks;
  const outgoing = isOutgoingDraft(item);
  const todo = useTodo(field(item, "todo_id"));
  const now = useTaskNow(todo);
  const sent = cardSent(item);
  // handled without a reply from here: nothing left to edit or send
  const filed = cardFiled(item);
  const dismissed = cardDismissed(item);
  const resolved = !!(sent || filed || dismissed);
  const busy = useFeed((s) => !!s.busy[item.id]);
  const sessionManager = useStore((s) => {
    for (const list of Object.values(s.sessions)) {
      const match = list.find((x) => x.session_id === item.conversation);
      if (match) return match.manager;
    }
    return undefined;
  });
  const [text, setText] = useState<string | null>(null);
  const [previewIdx, setPreviewIdx] = useState<number | null>(null);
  const [brokenImages, setBrokenImages] = useState<Record<number, boolean>>({});
  const attemptRef = useRef<{ cardId: string; draft: string; clientId: string } | null>(null);
  const headingId = useId();
  const itemId = outgoing ? undefined : item.ref;
  const source = field(item, "source");
  const note = field(item, "note")?.trim();
  const replyTo = outgoing ? field(item, "reply_to")?.trim() : undefined;
  const mentions = useMemo(() => (outgoing ? draftMentions(item) : []), [item, outgoing]);
  const images = useMemo(() => draftImages(item), [item]);
  const imageURLs = useMemo(() => (images.length > 0 ? images.map((img) => img.src) : EMPTY_URLS), [images]);
  const signedImageURLs = useSignedURLs(imageURLs);
  const viewerImages = useMemo<ViewerImage[]>(
    () =>
      images.map((img, idx) => ({
        id: img.id || `${item.id}:${idx}`,
        src: signedImageURLs[idx] || img.src,
        mime: img.mime,
        name: img.name,
        label: img.name,
      })),
    [images, item.id, signedImageURLs],
  );
  useEffect(() => {
    setBrokenImages({});
    setPreviewIdx(null);
  }, [item.id]);

  // A legacy draft with no manager can still infer the owner from a unique list match.
  const lookupOwner = !resolved && !!itemId && !sessionManager && !feedItemManager(item);
  const inboxMatches = useInbox((s) => lookupOwner && s.fullPending ? [] : s.items.filter((x) => x.id === itemId), lookupOwner);
  const fallbackManager = sessionManager ?? (inboxMatches.length === 1 ? inboxMatches[0].manager : undefined);
  const senderHeaders = draftHeaders(item, fallbackManager);
  const manager = senderHeaders[MANAGER_HEADER];
  const routedItem = useInbox((s) => s.history.find((x) => x.id === itemId && sameManager(x.manager, manager)), false);
  const inboxItem = inboxMatches.find((x) => sameManager(x.manager, manager)) ?? routedItem;
  const inboxLoaded = useInbox((s) => !lookupOwner || (s.loaded && !s.fullPending), false);
  useEffect(() => {
    if (itemId && inboxLoaded && !resolved && !inboxItem) void loadRoutedItem(itemId, manager);
  }, [itemId, inboxLoaded, resolved, inboxItem, manager]);
  const eligibleSenders = !outgoing && !resolved && Boolean(itemId) && (
    inboxItem ? isEligibleInboxSenderItem(inboxItem) : isEligibleSenderSource(source)
  );
  const senders = useInboxSenders({
    itemId,
    manager,
    headers: senderHeaders,
    enabled: eligibleSenders,
  });
  const senderScope = `${item.id}\0${itemId ?? ""}\0${manager ?? ""}`;
  const sender = useOutboundSenderSelection({
    scopeKey: senderScope,
    options: senders.options,
    defaultSender: senders.defaultSender,
    busy,
    loading: eligibleSenders && senders.loading,
  });
  const draft = text ?? field(item, "draft") ?? "";
  const tone = useOutboundToneAdapt(sender, {
    scopeKey: senderScope,
    enabled: !resolved && eligibleSenders,
    text: draft,
    onApplyText: setText,
    manager,
    headers: senderHeaders,
    disabled: busy,
  });
  const displayed = sent?.text ?? draft;
  const blank = resolved ? undefined : draftPlaceholder(draft);
  const dismiss = async () => {
    try {
      const receipt = await dismissMessage(item);
      if (!receipt) return;
      toast(t(outgoing ? "assistant-task-actions.discarded_not_sent" : "assistant-task-actions.dismissed_not_sent"), "ok", {
        label: t("assistant-task-actions.undo_dismiss"),
        run: () => {
          void undoDismissMessage(item, receipt).then(
            (restored) => restored && toast(t("assistant-task-actions.dismiss_undone"), "ok"),
            (e) => toast(t("assistant-task-actions.undo_dismiss_failed", { error: String(e instanceof Error ? e.message : e) }), "error"),
          );
        },
      });
    } catch (e) {
      toast(t("assistant-task-actions.dismiss_failed", { error: String(e instanceof Error ? e.message : e) }), "error");
    }
  };
  const send = async () => {
    if (!outgoing && (!sender.canSend || tone.converting)) return;
    const selectedSender = outgoing ? undefined : sender.effectiveSelected;
    let clientId: string | undefined;
    if (selectedSender) {
      if (attemptRef.current?.cardId === item.id && attemptRef.current.draft === draft) {
        clientId = attemptRef.current.clientId;
      } else {
        clientId = uuid();
        attemptRef.current = { cardId: item.id, draft, clientId };
      }
    }
    try {
      if (await sendMessage(item, draft, selectedSender, clientId)) {
        attemptRef.current = null;
        toast(t(outgoing ? "assistant-task-actions.outgoing_sent_done" : "assistant-task-actions.sent_done"), "ok");
      }
    } catch (e) {
      if (e instanceof ApiError) {
        if (e.body?.delivered === "none") attemptRef.current = null;
        const code = typeof e.body?.code === "string" ? e.body.code : undefined;
        if (itemId && isSenderInvalidationCode(code)) {
          invalidateInboxSenders(itemId, manager);
        }
      }
      toast(t("assistant-task-actions.send_failed", { error: String(e instanceof Error ? e.message : e) }), "error");
    }
  };
  const status = now?.status;
  const offered = item.body?.card;
  const aside: MenuItem[] = outgoing ? [] : [
    ...(cardOffer(offered, "later", true).offered ? [{ key: "later", label: t("assistant-task-actions.later"), detail: t("assistant-task-actions.later_detail"), onSelect: () => later(item.id) }] : []),
    ...(cardOffer(offered, "dismiss", true).offered ? [{ key: "dismiss", label: t("assistant-task-actions.dismiss_draft"), detail: t("assistant-task-actions.dismiss_draft_detail"), onSelect: () => void dismiss() }] : []),
  ];
  const headerName = outgoing
    ? [sourceDisplayLabel(source), field(item, "chat") || field(item, "chat_id")].filter(Boolean).join(" · ")
    : [field(item, "sender"), field(item, "chat")].filter(Boolean).join(" · ");
  const headerWord = sent
    ? t(outgoing ? "assistant-task-actions.sent_as_you" : "assistant-task-actions.replied_as_you")
    : dismissed
      ? t(outgoing ? "assistant-task-actions.discard_draft" : "assistant-task-actions.dismiss_draft")
      : filed
        ? t("assistant-task-actions.filed_title")
        : t(outgoing ? "assistant-task-actions.outgoing_draft_title" : "assistant-task-actions.draft_waiting");
  const theySaid = field(item, "text");
  const canSend = outgoing
    ? !blank && (Boolean(draft.trim()) || images.length > 0)
    : !blank && Boolean(draft.trim()) && sender.canSend && !tone.converting;

  return (
    <div
      className="flex flex-col gap-2.5 rounded-card bg-surface p-4 shadow-card"
      data-testid="message-card"
      data-outgoing-draft={outgoing ? "true" : undefined}
    >
      {/* the shell every waiting card has (card audit P1): what it waits on you for, then who it is from on a line of its
          own, the one question, and the message and the reply in neutral blocks; colour only once it is sent */}
      <div className="flex flex-col gap-1.5">
        <CardHead
          word={headerWord}
          name={headerName}
          nameLine
          settled={resolved}
          right={sent ? <When at={sent.at} className="text-ink-3" /> : <Icon name={source === "mail" ? "mail" : "chat"} size={13} className="text-ink-3" />}
        />
        {!resolved && !outgoing && <CardQuestion>{t("assistant-task-actions.draft_question")}</CardQuestion>}
        {outgoing && (replyTo || mentions.length > 0) && (
          <div className="flex flex-wrap items-center gap-1.5 text-label text-ink-2">
            {replyTo && (
              <span data-testid="draft-reply-to" className="rounded-control bg-field px-2 py-0.5 text-ink-2">
                {t("assistant-task-actions.reply_in_thread")}
              </span>
            )}
            {mentions.map((m, idx) => (
              <span
                key={`${m.id ?? ""}:${m.name ?? idx}`}
                data-testid="draft-mention"
                className="rounded-control bg-accent-tint px-2 py-0.5 font-medium text-accent"
              >
                @{m.name || m.id}
              </span>
            ))}
          </div>
        )}
      </div>
      {(!outgoing || theySaid) && (
        <CardBlock label={t("assistant-task-actions.draft_they_said")}>
          <div className="text-meta whitespace-pre-line [overflow-wrap:anywhere]">{theySaid}</div>
        </CardBlock>
      )}
      {todo && status && (
        <button type="button" onClick={() => openTask(todo.id)} className="flex items-center gap-2 rounded-control bg-field px-3 py-2 text-left text-tree-row hover:bg-hover">
          <TaskMark status={status} />
          <span className="font-semibold">{todo.title}</span>
          <span className="min-w-0 flex-1 truncate text-ink-2">{progressOf(now?.lead)?.text || statusWord(status, now?.wait)}</span>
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
      <CardBlock tone={sent ? "sent" : resolved ? "settled" : "neutral"} labelId={headingId}
        label={<><Icon name={sent ? "check" : resolved ? "archive" : "pencil"} size={12} />{resolved ? t("assistant-task-actions.draft_reply_label") : t(outgoing ? "assistant-task-actions.outgoing_draft_title" : "assistant-task-actions.draft_from_progress")}</>}>
        {!resolved ? (
          <ReplyDraftEditor
            value={draft}
            disabled={busy}
            onChange={(e) => setText(e.target.value)}
            aria-labelledby={headingId}
            editHint={t("assistant-task-actions.draft_editable")}
            className="text-card-title"
          />
        ) : displayed && (
          <div className="whitespace-pre-line text-card-title">{displayed}</div>
        )}
      </CardBlock>
      {images.length > 0 && (
        <div className="flex flex-wrap gap-2" data-testid="draft-images">
          {images.map((img, idx) => {
            const broken = !!brokenImages[idx];
            const signedSrc = signedImageURLs[idx];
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
                    "group relative overflow-hidden rounded-control border border-line bg-field text-left",
                    !broken && "cursor-zoom-in focus-visible:ring-2 focus-visible:ring-accent",
                  )}
                >
                  {broken ? (
                    <div className="flex h-24 w-36 flex-col items-center justify-center gap-1 px-2 text-center text-[11px] text-red" data-testid="draft-image-broken">
                      <Icon name="image" size={16} />
                      <span>{t("assistant-task-actions.draft_image_missing")}</span>
                    </div>
                  ) : signedSrc ? (
                    <img
                      src={signedSrc}
                      alt={img.name}
                      loading="lazy"
                      onError={() => setBrokenImages((prev) => ({ ...prev, [idx]: true }))}
                      className="block h-24 w-auto max-w-[198px] object-cover transition-transform duration-150 group-hover:scale-[1.02]"
                    />
                  ) : (
                    <div className="flex h-24 w-36 items-center justify-center text-ink-3" aria-hidden="true">
                      <Icon name="image" size={18} />
                    </div>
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
      {blank && <div className="text-label text-red">{t("assistant-task-actions.draft_blank", { blank })}</div>}
      {!resolved && eligibleSenders && <OutboundSenderPicker selection={sender} tone={tone} className="mt-0" />}
      {filed && <div className="text-label text-ink-2">{t("assistant-task-actions.filed_not_sent")}</div>}
      {dismissed && <div className="text-label text-ink-2">{t(outgoing ? "assistant-task-actions.discarded_not_sent" : "assistant-task-actions.dismissed_not_sent")}</div>}
      {!resolved && (
        // Send is the card's one answer, the width of the card on a phone and at its right on a wider screen (card audit
        // P1); Later and Don't handle are in ⋯, as on a decision (#23314), where the hub offers them (`body.card`, #24222)
        <div
          data-draft-actions
          className="sticky bottom-[var(--chat-sticky-bottom,0px)] z-[1] -mx-4 -mt-1 -mb-4 flex flex-wrap items-center gap-2 rounded-b-card bg-surface px-4 pt-2 pb-4 sm:flex-nowrap"
        >
          <Button tone="accent" busy={busy} disabled={busy || !canSend} onClick={send} className="min-h-11 max-sm:flex-1 sm:ml-auto" testId="message-draft-send">
            {t("assistant-task-actions.send")}
          </Button>
          {outgoing && (
            <Button disabled={busy} onClick={() => void dismiss()} className="min-h-11" testId="message-draft-discard">
              {t("assistant-task-actions.discard_draft")}
            </Button>
          )}
          {aside.length > 0 && <IconButton icon="more" label={t("assistant-task-actions.more_actions")} onClick={menu.open} active={Boolean(menu.anchor)} disabled={busy} size={44} />}
          {aside.length > 0 && menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} side="top" align="right" width={264} items={aside} />}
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
