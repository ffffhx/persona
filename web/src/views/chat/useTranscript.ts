import { conversationDeleted, onConversationDeleted } from "../../lib/conversation-deleted";
// A session's items: the newest page over HTTP, then live over the WebSocket (docs/protocol/protocol.md "Continuity of items").
import { useCallback, useEffect, useRef, useState } from "react";
import { api, ApiError, errorText, isAbort, READ_TIMEOUT_MS, sessionPath } from "../../lib/api";
import { sessionLoadError } from "../../lib/session-link";
import { getState, listenSession, markConversationDeleted, send, type ItemsEvent } from "../../lib/store";
import { afterPull, afterPush, FRESH_TALLY, newestItemAt, notLive as tallyNotLive, RevWatch, shouldPull, type StaleTally } from "../../lib/stale-page";
import { isInterruptNotice, mergeItems, withoutFolded } from "../../lib/turns";
import { chosenManager, stampedHeaders } from "../../lib/manager-choice";
import { readingWindow } from "../../lib/chat-reading-place";
import { discardFeedCache, discardMemoryPage, feedCacheScope, readFeedCache, readMemoryPage, writeFeedCache, writeMemoryPage, type FeedCache } from "../../lib/feed-cache";
import type { Item, ItemsPage } from "../../lib/types";
import { createTextThrottle, type TextThrottle } from "../../ui/stream/throttle";
import { unlandedLive } from "../../lib/live-text";
import { clearLive } from "../../lib/live";

const PAGE_TAIL = "fold_work=1&lazy_images=1";
const PAGE = `turns=2&${PAGE_TAIL}`;
/** How often a page checks whether it is behind (a pure comparison; nothing is asked unless it is, lib/stale-page.ts). */
const STALE_TICK_MS = 2000;
/** When each session was last asked for what its stream may have lost: kept across remounts, so reopening a page does not ask again at once. */
const lastPulls = new Map<string, number>();
/** After an older page fails, loadEarlier waits this long before asking again (scrolling at the top calls it on every tick), doubling up to the cap. */
const EARLIER_RETRY_MS = 3000;
const EARLIER_RETRY_MAX_MS = 30_000;
/** How long ended stream text stays visible while waiting for its persisted reply item to land,
 *  avoiding an empty-gap flash when `delta: ""` arrives ahead of `items`. */
export const LIVE_END_HOLD_MS = 5000;

/** The first page refused because reading it would start the agent: one its engine let go (Paseo's closed and archived
 *  agents), which only a watched chat reads (docs/integrations/paseo.md "Content", #8132). The subscribe that follows
 *  loads it, and its backlog brings the page. */
const isNotLoaded = (e: unknown) => e instanceof ApiError && e.code === "not_loaded";

/** Tests only: forget the asks, as a fresh page load does (each sync case starts its clock at the same moment again). */
export function resetStalePullsForTests() {
  lastPulls.clear();
}

const TRANSIENT_HISTORY_RE = /:(?:live:\d+:\d+|settled:\d+|revision:[0-9a-f]+|cut:\d+)(?=:|$)/g;

/** Underlying transcript history id without Antigravity's transient `:live:` / `:settled:` / `:revision:` / `:cut:` overlays. */
export function historyBase(h?: string): string {
  return h ? h.replace(TRANSIENT_HISTORY_RE, "") : "";
}

/** Whether two history ids belong to the same underlying transcript (differing only by a transient live/settled overlay). */
export function sameHistoryFamily(a?: string, b?: string): boolean {
  return Boolean(a && b && historyBase(a) === historyBase(b));
}

// AGY hashes created_at into item ids. The native export replaces the live
// timestamp, so a full page owns every block of the steps it covers. Keep
// older pages and later pushes, including identical prompts at other steps.
function outsidePage(have: Item[], page: Item[], history?: string): Item[] {
  if (!page.length || !history?.startsWith("agy:")) return withoutFolded(have, page);
  const first = page[0].seq, last = page[page.length - 1].seq;
  return have.filter((i) => i.seq < first || i.seq > last);
}

// Older AGY runtimes resend the entire export on a live revision. Limit it
// before it reaches the in-flight read, feed cache or React. Like the SDK,
// count text + images of one prompt once and never split a native step.
function replayTail(items: Item[]) {
  let start = items.length, turns = 0;
  while (start && items.length - start < 500 && turns < 2) {
    const item = items[--start];
    if (item.role === "user" && (item.kind === "text" || item.kind === "image")) turns++;
    while (start && items[start - 1].seq === item.seq) start--;
  }
  return start ? items.slice(start) : items;
}

export interface Transcript {
  items: Item[];
  /** Identity of the currently loaded history, independent of how many earlier pages are visible. */
  history?: string;
  loading: boolean;
  /** The hub's first page came or failed: until then a cached page says nothing about what went in since. */
  firstRead: boolean;
  error: string;
  hasMore: boolean;
  loadingEarlier: boolean;
  loadEarlier: () => Promise<void>;
  expandFold: (fold: Item) => Promise<boolean | void>;
  /** The reply as it is written, before the transcript has it: the headless assistant's, or an agent's as Claude shows it
   *  (a Claude session Persona started; docs/integrations/claude-integration.md "Live replies"). "" for none. */
  streaming: string;
  /** The stream keeps losing items (the page got them by asking): say so, with a reload. */
  notLive: boolean;
  reload: () => void;
}

/** One delta: the reply so far is throttled; "" (the turn's end) goes out at once and drops what was pending. */
export function applyDelta(t: TextThrottle, text: string): void {
  if (text) t.push(text);
  else t.flush("");
}

export interface TranscriptCache {
  scope: string;
  manager?: string;
}

/** Without `cache` (any chat but the main conversation) the page comes from this tab's memory. */
function cachedPage(mid: string, sid: string, cache?: TranscriptCache, manager?: string): FeedCache | null {
  const reading = readingWindow(mid, sid, manager ?? cache?.manager);
  if (reading) return reading;
  if (!cache) return readMemoryPage(feedCacheScope(), mid, sid);
  const page = readFeedCache(cache.scope);
  return page?.machineID === mid && page.sessionID === sid && (page.manager ?? "") === (cache.manager ?? "") ? page : null;
}

/** `updatedAt` and `rev`: the session's `updated_at` and `rev` from the list (a subagent's `updated_at` from its parent's;
 *  it has no rev), what the stale-page check compares; the hub's `revs` event moves the rev too.
 *  `assistant`: a Persona conversation, whose live text is the headless assistant's whole reply so far (any reply item
 *  ends it); otherwise it is an agent's message as Claude shows it, which the transcript replaces by its start. */
export function useTranscript(mid: string, sid: string, opts: { manager?: string; starting?: boolean; updatedAt?: string; rev?: number; cache?: TranscriptCache; assistant?: boolean; working?: boolean } = {}): Transcript {
  const [initial] = useState(() => cachedPage(mid, sid, opts.cache, opts.manager));
  const [items, setItems] = useState<Item[]>(initial?.items ?? []);
  const [loading, setLoading] = useState(!initial);
  const [firstRead, setFirstRead] = useState(false);
  const [error, setError] = useState("");
  const [hasMore, setHasMore] = useState(initial?.hasMore ?? false);
  const [loadingEarlier, setLoadingEarlier] = useState(false);
  const [streaming, setStreaming] = useState("");
  const [nonce, setNonce] = useState(0);
  const [notLive, setNotLive] = useState(false);
  const cacheScope = opts.cache?.scope;
  const cacheManager = opts.cache?.manager ?? "";
  const manager = opts.manager;
  // This is only the latest page and its live additions, never older pages or expanded folds.
  const snapshot = useRef<{ scope: string; page: FeedCache } | null>(initial && cacheScope ? { scope: cacheScope, page: initial } : null);
  const updatedAt = useRef(opts.updatedAt);
  updatedAt.current = opts.updatedAt;
  const rev = useRef(opts.rev);
  rev.current = opts.rev;
  const workingRef = useRef(Boolean(opts.working));
  workingRef.current = Boolean(opts.working);
  const revWatch = useRef<RevWatch | null>(null); // the shown conversation's, for the list's rev as it changes
  const covered = useRef(0); // the last transcript line we have without a gap
  const history = useRef("");
  const itemsRef = useRef<Item[]>([]);
  itemsRef.current = items;
  const hasMoreRef = useRef(hasMore);
  hasMoreRef.current = hasMore;
  const rewriteKeep = useRef<{ mid: string; sid: string; items: Item[]; hasMore: boolean } | null>(null);
  const gapTimer = useRef<number | undefined>(undefined);
  // Bumped whenever the shown conversation starts over (another session, or the file was rewritten): an older page or a
  // fold asked for before that is dropped when it lands, so it never merges into the conversation shown by then.
  const generation = useRef(0);
  const earlierInFlight = useRef(false); // set at once, unlike loadingEarlier, so scroll events before a render do not ask twice
  const rewrite = useRef<() => void>(() => {}); // the effect's cache invalidation, shared with older-page reads below
  const softRefresh = useRef<(nextHistory: string) => void>(() => {}); // same-base transient live/settled refresh, shared with older-page reads below
  // The back-off after a failed older page: when loadEarlier may ask again, and how long the last wait was.
  const earlierRetryAt = useRef(0);
  const earlierWait = useRef(0);
  // The live text (the whole message so far: the assistant's about every 80 ms, an agent's a batch of lines at a time;
  // "" when it ends) re-renders the chat at most once per throttle interval (ui/stream/throttle.ts), the last one never
  // dropped; the end and the reply's item at once. Only the newest items touch it: an older page or an opened fold is
  // never the reply being written.
  const deltas = useRef<TextThrottle>(null!);
  deltas.current ??= createTextThrottle(setStreaming);
  const assistant = Boolean(opts.assistant);
  // an agent's last delta as it came, and what of it the page shows (lib/live-text.ts)
  const liveRaw = useRef("");
  const liveShown = useRef("");

  const apply = useCallback((batch: Item[]) => {
    if (!batch.length) return;
    itemsRef.current = mergeItems(itemsRef.current, batch);
    setItems((have) => mergeItems(have, batch));
  }, []);

  useEffect(() => {
    let dead = false;
    const ctl = new AbortController();
    let assistantLive = "";
    let liveFloorSeq = 0;
    let liveEndTimer: number | undefined;
    const cancelLiveEnd = () => {
      if (liveEndTimer !== undefined) {
        clearTimeout(liveEndTimer);
        liveEndTimer = undefined;
      }
    };
    const clearLiveText = () => {
      cancelLiveEnd();
      assistantLive = "";
      liveFloorSeq = 0;
      liveRaw.current = liveShown.current = "";
      deltas.current.flush("");
    };
    const holdUntilLanded = (text: string, until = Date.now() + LIVE_END_HOLD_MS * 6) => {
      // Keep streamed text visible until the persisted reply lands; extend while working up to 6x LIVE_END_HOLD_MS.
      deltas.current.flush(text);
      cancelLiveEnd();
      liveEndTimer = window.setTimeout(() => {
        liveEndTimer = undefined;
        if (dead) return;
        if (workingRef.current && Date.now() < until) holdUntilLanded(text, until);
        else clearLiveText();
      }, LIVE_END_HOLD_MS);
    };
    const offDeleted = onConversationDeleted((machine, session) => {
      if (machine !== mid || session !== sid) return;
      dead = true;
      ctl.abort();
      generation.current++;
      snapshot.current = null;
      cancelLiveEnd();
      assistantLive = "";
      liveRaw.current = liveShown.current = "";
      setItems([]);
      setStreaming("");
      deltas.current.cancel();
      send({ type: "unsubscribe", machine_id: mid, session_id: sid });
    });
    // Older pages and folds still on their way were asked for from what is shown now: they must not land on what replaces it.
    const disownReads = () => {
      generation.current++;
      earlierInFlight.current = false;
      setLoadingEarlier(false);
    };
    disownReads();
    const keptRewrite = rewriteKeep.current?.mid === mid && rewriteKeep.current?.sid === sid ? rewriteKeep.current : null;
    rewriteKeep.current = null;
    const kept = snapshot.current;
    const cached = keptRewrite ? null : (cacheScope && kept?.scope === cacheScope && kept.page.machineID === mid && kept.page.sessionID === sid && (kept.page.manager ?? "") === cacheManager
      ? kept.page : cachedPage(mid, sid, opts.cache, opts.manager));
    if (!keptRewrite) {
      setItems(cached?.items ?? []);
      setHasMore(cached?.hasMore ?? false);
      deltas.current.flush("");
      liveRaw.current = liveShown.current = "";
    }
    setLoading(!cached && !keptRewrite);
    setFirstRead(false);
    setError("");
    covered.current = 0;
    history.current = cached?.history ?? "";
    earlierRetryAt.current = 0;
    earlierWait.current = 0;
    setNotLive(false);
    let tally: StaleTally = FRESH_TALLY;
    let lastArrival = Date.now();
    let ready = false; // the first page is in
    let pulling = false;
    let checkedFor: string | undefined;
    // Starts from the rev the first read below covers: a move heard while that read is on its way is asked about.
    const revs = new RevWatch(rev.current);
    revWatch.current = revs;
    const pullKey = `${mid}/${sid}`;
    let latest = cached?.items ?? [];
    let latestMore = cached?.hasMore ?? false;
    let pendingItems: Item[] = []; // pushes after the HTTP request started win over its answer
    let pendingHistory = "";
    let transientInFlight = false;
    let transientAgain = false;
    let transientPending: Item[] = [];
    // The first read was refused as not_loaded (isNotLoaded): the chat keeps loading until the subscribe's items come,
    // instead of showing the refusal for the second or three the load takes (#8321). It shows the refusal, with Retry,
    // only when none came within a read's time (this timer): past the hub's own limits for a backlog (the watch's, then
    // the read's), so a backlog the hub could not read shows then too.
    let refused: number | undefined;
    const endRefused = (error = "") => {
      clearTimeout(refused);
      refused = undefined;
      setError(error);
      setLoading(false);
      setFirstRead(true);
    };
    const memoryScope = cacheScope ? null : feedCacheScope();
    // The newest page may start after everything the cached one holds, with turns missing between them: showing both
    // would hide that hole, so the page takes over and older history loads on scroll.
    const skipsCached = (page: Item[]) => page.length > 0 && page[0].seq > (cached?.items.at(-1)?.seq ?? Infinity);
    const save = () => {
      if (!cacheScope) {
        writeMemoryPage(memoryScope, { machineID: mid, sessionID: sid, items: latest, hasMore: latestMore, history: history.current || undefined });
        return;
      }
      if ((chosenManager() ?? "") !== cacheManager) return;
      // The store may have accepted a new main before React unmounts this chat. Its old request must not
      // recreate the discarded cache in that interval, even though the credential scope is unchanged.
      const assistant = getState().assistant;
      if (assistant && (assistant.main !== sid || assistant.machine_id !== mid)) return;
      const page: FeedCache = { machineID: mid, sessionID: sid, manager: cacheManager, items: latest, hasMore: latestMore, history: history.current || undefined };
      snapshot.current = { scope: cacheScope, page };
      writeFeedCache(cacheScope, page);
    };
    const remember = (batch: Item[], gap = false) => {
      if (!ready) pendingItems = mergeItems(pendingItems, batch);
      if (transientInFlight) transientPending = mergeItems(transientPending, batch);
      latest = mergeItems(latest, batch);
      if (ready && !gap) save(); // a page with a hole is not kept: the fill saves once it is closed
    };
    const rewritten = () => {
      dead = true; // invalidate in-flight reads before React runs the next effect
      generation.current++;
      if (cacheScope) discardFeedCache(cacheScope);
      else discardMemoryPage(memoryScope, mid, sid);
      snapshot.current = null;
      rewriteKeep.current = itemsRef.current.length ? { mid, sid, items: itemsRef.current, hasMore: hasMoreRef.current } : null;
      setNonce((x) => x + 1);
    };
    rewrite.current = rewritten;
    // Coalesced in-place refresh for same-base transient history switches (AGY `:live:` / `:settled:`):
    // keeps rendered items, `hasMore`, feed cache and WebSocket subscription intact while fetching the fresh tail.
    const refreshTransient = (nextHistory: string) => {
      history.current = nextHistory;
      if (transientInFlight) {
        transientAgain = true;
        return;
      }
      transientInFlight = true;
      transientPending = [];
      void (async () => {
        try {
          const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?${PAGE}`, { signal: ctl.signal, headers: stampedHeaders(manager) });
          if (dead) return;
          if (p.history && history.current && !sameHistoryFamily(p.history, history.current)) {
            rewritten();
            return;
          }
          const batch = p.items ?? [];
          const nextFloor = batch.length ? batch[0].seq : Infinity;
          const mergedTail = mergeItems(batch, outsidePage(transientPending, batch, p.history));
          const hadOlder = Number.isFinite(nextFloor) && itemsRef.current.some((i) => i.seq < nextFloor);
          const mergeNext = (have: Item[]) => {
            if (!batch.length) return [];
            const older = Number.isFinite(nextFloor) ? withoutFolded(have.filter((i) => i.seq < nextFloor), mergedTail) : [];
            return mergeItems(older, mergedTail);
          };
          itemsRef.current = mergeNext(itemsRef.current);
          setItems(mergeNext);
          latest = mergedTail;
          latestMore = Boolean(p.has_more);
          setHasMore((prev) => (hadOlder ? prev : latestMore));
          if (p.history) history.current = p.history;
          save();
          showLive(mergedTail);
          covered.current = p.to_seq ?? Math.max(0, ...batch.map((i) => i.seq));
          lastArrival = Date.now();
        } catch {
          // Keep existing rendered items intact on transient refresh errors; next push or stale pull recovers.
        } finally {
          transientInFlight = false;
          if (!dead && transientAgain) {
            transientAgain = false;
            refreshTransient(history.current);
          }
        }
      })();
    };
    softRefresh.current = refreshTransient;

    // The live text against the newest items, after they changed (`batch`) or a delta came: the assistant's ends at
    // its reply's item; an agent's shows what of its message the latest one does not hold (lib/live-text.ts).
    // When `delta: ""` arrives before the persisted item lands, hold the latest streamed text until that item arrives
    // (or a turn-ending notice / safety timeout clears it) so the reply never flashes out and back in.
    const endsAssistantLive = (i: Item) =>
      i.seq > liveFloorSeq
      && ((i.role === "assistant" && i.kind === "text" && Boolean(i.text?.trim()))
        || (liveEndTimer !== undefined && (Boolean(i.model_refusal) || isInterruptNotice(i))));
    const showLive = (batch?: Item[]) => {
      if (assistant) {
        if (batch?.some(endsAssistantLive)) clearLiveText();
        return;
      }
      const want = liveRaw.current && unlandedLive(liveRaw.current, latest);
      if (!want) {
        cancelLiveEnd();
        liveRaw.current = "";
      }
      if (want === liveShown.current) return;
      liveShown.current = want;
      if (!want || batch) deltas.current.flush(want); // the end, and what items took off, at once
      else deltas.current.push(want);
    };
    const onDelta = (text: string) => {
      if (assistant) {
        if (text) {
          if (!assistantLive) liveFloorSeq = Math.max(covered.current, itemsRef.current.at(-1)?.seq ?? 0);
          cancelLiveEnd();
          assistantLive = text;
          applyDelta(deltas.current, text);
          return;
        }
        if (assistantLive) {
          holdUntilLanded(assistantLive);
          return;
        }
        applyDelta(deltas.current, "");
        return;
      }
      if (!text && (liveRaw.current || liveShown.current)) {
        const shown = liveRaw.current && unlandedLive(liveRaw.current, latest);
        if (shown) {
          liveShown.current = shown;
          holdUntilLanded(shown);
          return;
        }
      }
      cancelLiveEnd();
      liveRaw.current = text;
      showLive();
    };

    const subscribe = () => !conversationDeleted(mid, sid) && send({ type: "subscribe", machine_id: mid, session_id: sid, since_seq: covered.current || undefined, lazy_images: true, fold_work: true });

    // Items after what we have, a page at a time (past 8 the newest page is cheaper); how many of them were new.
    const pull = async (): Promise<number> => {
      const sent = revs.sending();
      let fresh = 0;
      for (let n = 0; n < 8 && !dead; n++) {
        const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?after_seq=${covered.current}&lazy_images=1`, { signal: ctl.signal, headers: stampedHeaders(manager) });
        if (dead) return fresh;
        if (p.history && history.current && p.history !== history.current) {
          if (sameHistoryFamily(p.history, history.current)) refreshTransient(p.history);
          else rewritten(); // the file was rewritten: start over
          return fresh;
        }
        const got = p.items ?? [];
        // Not what the stream brought while this was on its way: those are merged as they are, and not a miss.
        fresh += got.filter((i) => i.seq > covered.current).length;
        apply(got);
        remember(got, Boolean(p.more_after));
        showLive(got);
        if (p.to_seq) covered.current = Math.max(covered.current, p.to_seq);
        lastArrival = Date.now();
        if (!p.more_after) {
          revs.answered(sent);
          return fresh;
        }
      }
      if (!dead) setNonce((x) => x + 1);
      return fresh;
    };
    const fillGap = async () => void (await pull());

    // The safety net (lib/stale-page.ts): the list says the transcript grew past what we hold and no push came. Not while
    // a refused first read waits for the backlog: that read is the one asked for, and the runtime refuses this one too.
    const checkStale = () => {
      if (dead || !ready || refused) return;
      const now = Date.now();
      const asked = updatedAt.current;
      if (!shouldPull({
        updatedAt: asked, lastItemAt: newestItemAt(itemsRef.current), revUnread: revs.unread, revMovedAt: revs.movedAt, lastArrival,
        lastPull: lastPulls.get(pullKey) ?? 0, checkedFor, now, visible: document.visibilityState === "visible", pulling,
      })) return;
      lastPulls.set(pullKey, now);
      pulling = true;
      pull()
        .then((fresh) => {
          checkedFor = asked;
          tally = afterPull(tally, fresh > 0 ? "found" : "empty");
        })
        .catch((e) => {
          if (!isAbort(e)) tally = afterPull(tally, "failed");
        })
        .finally(() => {
          pulling = false;
          if (!dead) setNotLive(tallyNotLive(tally));
        });
    };
    const staleTimer = window.setInterval(checkStale, STALE_TICK_MS);
    document.addEventListener("visibilitychange", checkStale);

    const onItems = (e: ItemsEvent) => {
      if (dead) return;
      if (e.history && history.current && e.history !== history.current) {
        if (sameHistoryFamily(e.history, history.current)) {
          if (ready) refreshTransient(e.history);
          else pendingHistory = e.history;
        } else {
          rewritten(); // the file was rewritten: start over
        }
        return;
      }
      if (e.history) history.current = e.history;
      if (!ready && e.history) pendingHistory = e.history;
      if (refused) endRefused(); // the watch brings the chat its first read could not
      const reset = e.from_seq === 0 && e.history?.startsWith("agy:");
      if (reset && e.items?.length && !e.more_after && e.has_more === undefined) {
        const tail = replayTail(e.items);
        if (tail !== e.items) e = { ...e, items: tail, has_more: true };
      }
      if (e.has_more !== undefined || reset) {
        // The replay of a subscribe without since_seq (the first read failed/refused, or a send reconcile) stands in for
        // that page without wiping already-loaded contiguous older turns. AGY also replays from zero on a rewrite.
        setError("");
        const fresh = e.items ?? [];
        const nextFloor = fresh.length ? fresh[0].seq : Infinity;
        const cur = ready ? itemsRef.current : (cached?.items ?? []);
        const skips = fresh.length > 0 && nextFloor > (cur.at(-1)?.seq ?? Infinity) + (reset ? 1 : 0);
        // A bounded runtime reset omits has_more. A gap now belongs to pagination.
        latestMore = e.has_more ?? (skips || latestMore);
        const hadOlder = !skips && Number.isFinite(nextFloor) && cur.some((i) => i.seq < nextFloor);
        if (skips) disownReads();
        setHasMore((prev) => (hadOlder ? prev : latestMore));
        const keep = (have: Item[]) => skips ? [] : outsidePage(have, fresh, e.history);
        latest = keep(latest);
        itemsRef.current = keep(itemsRef.current);
        setItems(keep);
      }
      const gap = e.from_seq !== undefined && covered.current > 0 && e.from_seq > covered.current;
      remember(e.items ?? [], gap);
      showLive(e.items ?? []);
      lastArrival = Date.now();
      if (e.items?.length && tally !== FRESH_TALLY) {
        tally = afterPush(tally); // the stream works
        setNotLive(false);
      }
      if (gap) {
        apply(e.items ?? []);
        // Started once per gap: a busy turn pushes every second or so, and restarting it on each push put the fill
        // off until the agent paused (#5355). The fill reads everything after `covered`, so later pushes need no timer.
        gapTimer.current ??= window.setTimeout(() => {
          gapTimer.current = undefined;
          void fillGap().catch(() => {});
        }, 1500);
        return;
      }
      apply(e.items ?? []);
      if (e.to_seq) covered.current = Math.max(covered.current, e.to_seq);
      if (e.more_after) {
        gapTimer.current ??= window.setTimeout(() => {
          gapTimer.current = undefined;
          void fillGap().catch(() => {});
        }, 1500);
      }
    };

    const off = listenSession(mid, sid, {
      items: onItems,
      delta: onDelta,
      rev: (r) => {
        if (!dead) revs.heard(r, Date.now());
      },
      // Every hello (the first one too) resubscribes from what the chat has. Before the first page is in that is
      // nothing: a subscribe without since_seq has the hub read and send that whole page again, while the read
      // below is on its way (a page load opens the socket and reads at once). The read subscribes when it is done.
      reconnected: () => {
        if (ready) subscribe();
      },
    });

    (async () => {
      try {
        const turns = keptRewrite ? Math.min(20, Math.max(2, keptRewrite.items.filter((i) => i.role === "user").length + 1)) : 2;
        const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?${turns > 2 ? `turns=${turns}&${PAGE_TAIL}` : PAGE}`, { signal: ctl.signal, headers: stampedHeaders(manager) });
        if (dead) return;
        if (pendingHistory && p.history && pendingHistory !== p.history && !sameHistoryFamily(pendingHistory, p.history)) {
          rewritten(); // a push already belongs to a newer transcript than this response
          return;
        }
        const batch = p.items ?? [];
        const replace = Boolean(keptRewrite) || !batch.length || skipsCached(batch) || Boolean(p.history && history.current && !sameHistoryFamily(p.history, history.current));
        if (replace) disownReads();
        const pushed = outsidePage(pendingItems, batch, p.history);
        const refreshed = (have: Item[]) => mergeItems(mergeItems(replace ? [] : outsidePage(have, batch, p.history), batch), pushed);
        itemsRef.current = refreshed(itemsRef.current);
        setItems(refreshed);
        latest = refreshed(latest);
        // A shorter tail can overlap an older cached page. The retained first item owns the pagination boundary.
        const keptStart = !replace && cached && cached.items[0]?.seq < batch[0].seq;
        latestMore = keptStart ? cached.hasMore : Boolean(p.has_more);
        setHasMore(latestMore);
        if (p.history) history.current = p.history;
        save();
        showLive(batch);
        covered.current = Math.max(covered.current, p.to_seq ?? Math.max(0, ...batch.map((i) => i.seq)));
        if (pendingHistory && p.history && pendingHistory !== p.history && sameHistoryFamily(pendingHistory, p.history)) {
          refreshTransient(pendingHistory);
        }
      } catch (e) {
        if (dead) return;
        if (keptRewrite) {
          setItems([]);
          setHasMore(false);
          deltas.current.flush("");
          liveRaw.current = liveShown.current = "";
        }
        if (e instanceof ApiError && e.code === "conversation_deleted") { markConversationDeleted(mid, sid); return; }
        // a session that is still starting has no transcript yet
        if (!opts.starting) {
          const text = sessionLoadError(errorText(e));
          if (isNotLoaded(e)) refused = window.setTimeout(() => endRefused(text), READ_TIMEOUT_MS);
          else setError(text);
        }
      } finally {
        if (!dead && !refused) {
          setLoading(false);
          setFirstRead(true);
        }
        lastArrival = Date.now();
        ready = true;
      }
      if (!dead) subscribe();
    })();

    return () => {
      dead = true;
      ctl.abort();
      offDeleted();
      off();
      clearTimeout(refused);
      cancelLiveEnd();
      deltas.current.cancel();
      clearTimeout(gapTimer.current);
      gapTimer.current = undefined; // the next session's first gap starts its own
      clearInterval(staleTimer);
      document.removeEventListener("visibilitychange", checkStale);
      clearLive(mid, sid);
      send({ type: "unsubscribe", machine_id: mid, session_id: sid });
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mid, sid, nonce, cacheScope, cacheManager, assistant, manager]);

  // After the effect above, which starts each conversation's watch from the rev it has then.
  useEffect(() => {
    revWatch.current?.heard(opts.rev, Date.now());
  }, [opts.rev]);

  const loadEarlier = useCallback(async () => {
    const first = itemsRef.current[0];
    if (!first || earlierInFlight.current || !hasMore || Date.now() < earlierRetryAt.current) return;
    const gen = generation.current;
    earlierInFlight.current = true;
    setLoadingEarlier(true);
    try {
      const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?${PAGE}&before_seq=${first.seq}`, { headers: stampedHeaders(manager) });
      if (gen !== generation.current) return;
      if (p.history && history.current && p.history !== history.current) {
        if (sameHistoryFamily(p.history, history.current)) {
          apply(p.items ?? []);
          setHasMore(Boolean(p.has_more));
          setError("");
          earlierRetryAt.current = 0;
          earlierWait.current = 0;
          softRefresh.current(p.history);
          return;
        }
        rewrite.current();
        return;
      }
      apply(p.items ?? []);
      setHasMore(Boolean(p.has_more));
      setError("");
      earlierRetryAt.current = 0;
      earlierWait.current = 0;
    } catch (e) {
      if (gen !== generation.current) return;
      // Kept in state for the caller to show; the next try waits instead of firing on every scroll tick.
      earlierWait.current = Math.min(earlierWait.current ? earlierWait.current * 2 : EARLIER_RETRY_MS, EARLIER_RETRY_MAX_MS);
      earlierRetryAt.current = Date.now() + earlierWait.current;
      setError(sessionLoadError(errorText(e)));
    } finally {
      // a start-over already cleared both for the conversation shown now
      if (gen === generation.current) {
        earlierInFlight.current = false;
        setLoadingEarlier(false);
      }
    }
  }, [mid, sid, hasMore, apply, manager]);

  const expandFold = useCallback(
    async (fold: Item): Promise<boolean> => {
      if (!fold.fold) return true;
      const gen = generation.current;
      let from = fold.seq;
      const out: Item[] = [];
      let complete = false;
      for (let n = 0; n < 20; n++) {
        const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?from_seq=${from}&through_seq=${fold.fold.through_seq}&lazy_images=1`, { headers: stampedHeaders(manager) });
        if (gen !== generation.current) return false;
        const batch = p.items ?? [];
        out.push(...batch);
        if (!p.more || !batch.length) {
          complete = !p.more;
          break;
        }
        from = batch[batch.length - 1].seq + 1;
      }
      apply(out);
      // The closeout's evidence reader needs to know a capped or superseded read; existing fold UI keeps the partial steps.
      return complete;
    },
    [mid, sid, apply, manager],
  );

  return { items, history: history.current, loading, firstRead, error, hasMore, loadingEarlier, loadEarlier, expandFold, streaming, notLive, reload: () => setNonce((x) => x + 1) };
}
