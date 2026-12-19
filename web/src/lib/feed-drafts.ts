// Actions on message draft cards in Needs you (inbox reply drafts and standalone outgoing drafts).
// Kept out of feed.ts so first-screen bundles only pay for these once lazy MessageDraft.tsx loads.
import { api, enc } from "./api";
import { t } from "../i18n";
import { getInbox, itemPath, withToken } from "./inbox";
import { conversationManager, defaultManager, MANAGER_HEADER, withManager } from "./manager-choice";
import { getState } from "./store";
import {
  cardDismissed,
  cardFiled,
  cardSent,
  draftOwnerOf,
  field,
  getFeedState,
  isOutgoingDraft,
  noteDraftOwner,
  receiveFeedItems,
  setFeedBusy,
  type FeedItem,
} from "./feed";

const currentCard = (card: FeedItem) => getFeedState().feeds[card.conversation]?.find((it) => it.id === card.id) ?? card;

/** A blank a draft leaves to fill in (a phrase in full-width lenticular brackets, {{link}}): it would go out as it is. */
export function draftPlaceholder(text: string): string | undefined {
  return /【[^】\n]*】|\{\{[^}\n]*\}\}/.exec(text)?.[0];
}

function draftHeaders(card: FeedItem, fallback?: string): Record<string, string> {
  const owner = draftOwnerOf(currentCard(card)) ?? draftOwnerOf(card) ?? conversationManager(card.conversation)
    ?? Object.values(getState().sessions).flat().find((s) => s.session_id === card.conversation)?.manager ?? fallback ?? defaultManager();
  // Include the default explicitly: otherwise api() inserts a later assistant selection.
  return { [MANAGER_HEADER]: owner };
}

/** Authenticated preview URL for one staged image attached to an outgoing draft card. */
export function draftMediaURL(card: FeedItem, index: number): string {
  const owner = draftOwnerOf(currentCard(card)) ?? draftOwnerOf(card) ?? conversationManager(card.conversation)
    ?? Object.values(getState().sessions).flat().find((s) => s.session_id === card.conversation)?.manager;
  return withToken(withManager(`/api/v1/assistant/feed/${enc(card.id)}/media/${index}`, owner)) ?? "";
}

function applyDraftReceipt(card: FeedItem, beforeBody: string | undefined, item: FeedItem, owner: string) {
  if (JSON.stringify(currentCard(card).body) !== beforeBody) return;
  noteDraftOwner(item, owner);
  receiveFeedItems([item]);
}

/**
 * "Send" on a message card: standalone outgoing drafts go through POST /assistant/feed/{id}/send; inbox reply drafts
 * go through POST /inbox/{id}/reply. Sends at most once per card and updates local feed state immediately.
 */
export async function sendMessage(card: FeedItem, text: string) {
  const outgoing = isOutgoingDraft(card);
  const itemId = card.ref;
  const st = getFeedState();
  const latest = () => currentCard(card);
  if ((!outgoing && !itemId) || st.busy[card.id] || cardSent(latest()) || cardFiled(latest()) || cardDismissed(latest())) return;
  const blank = draftPlaceholder(text);
  if (blank) throw new Error(t("lib-feed.draft_blank", { blank }));
  setFeedBusy(card.id, true);
  try {
    if (outgoing) {
      const headers = draftHeaders(card);
      const res = await api<{ item?: FeedItem; already?: boolean }>(`/assistant/feed/${enc(card.id)}/send`, { method: "POST", json: { text }, headers });
      if (res?.item) {
        noteDraftOwner(res.item, headers[MANAGER_HEADER]);
        receiveFeedItems([res.item]);
      } else {
        const now = latest();
        if (!cardSent(now)) receiveFeedItems([{ ...now, body: { ...now.body, sent_at: new Date().toISOString(), sent: text } }]);
      }
      return true;
    }
    const listed = getInbox().items.filter((it) => it.id === itemId);
    const manager = conversationManager(card.conversation) ?? (listed.length === 1 ? listed[0].manager : undefined);
    await api(`${itemPath(itemId!)}/reply`, { method: "POST", json: { text, card: card.id }, headers: draftHeaders(card, manager) });
    const now = latest();
    if (!cardSent(now)) receiveFeedItems([{ ...now, body: { ...now.body, sent_at: new Date().toISOString(), sent: text } }]);
    return true;
  } finally {
    setFeedBusy(card.id, false);
  }
}

/** Resolve only this draft on the hub. Send and dismiss share a synchronous admission guard. */
export async function dismissMessage(card: FeedItem): Promise<string | undefined> {
  const st = getFeedState();
  const latest = currentCard(card);
  if (card.kind !== "message" || st.busy[card.id] || cardSent(latest) || cardFiled(latest) || cardDismissed(latest)) return;
  const headers = draftHeaders(card);
  const beforeBody = JSON.stringify(latest.body);
  setFeedBusy(card.id, true);
  try {
    const result = await api<{ item: FeedItem; dismissal_id: string }>(`/assistant/feed/${enc(card.id)}/dismiss`, {
      method: "POST", json: { draft: field(card, "draft") ?? "" }, headers,
    });
    applyDraftReceipt(card, beforeBody, result.item, headers[MANAGER_HEADER]);
    return result.dismissal_id;
  } finally {
    setFeedBusy(card.id, false);
  }
}

/** Undo names the dismissal receipt, so a newer draft or decision cannot be overwritten. */
export async function undoDismissMessage(card: FeedItem, dismissalId: string): Promise<boolean> {
  const st = getFeedState();
  if (!dismissalId || st.busy[card.id]) return false;
  const headers = draftHeaders(card);
  const beforeBody = JSON.stringify(currentCard(card).body);
  setFeedBusy(card.id, true);
  try {
    const result = await api<{ item: FeedItem }>(`/assistant/feed/${enc(card.id)}/undo-dismiss`, {
      method: "POST", json: { dismissal_id: dismissalId }, headers,
    });
    applyDraftReceipt(card, beforeBody, result.item, headers[MANAGER_HEADER]);
    const now = currentCard(card);
    return !cardDismissed(now) && !cardSent(now) && !cardFiled(now);
  } finally {
    setFeedBusy(card.id, false);
  }
}
