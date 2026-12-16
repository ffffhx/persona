// Unified stick-to-bottom scroll state machine shared by ALL conversation views
// (ChatView, ConnectorThread, AgentsView, LarkThread).
//
// Single source of truth for:
// - 80 px bottom pin threshold (PIN_THRESHOLD)
// - Immediate unpin on upward wheel / touch / key (incl. Shift+Space) / scrollbar drag / upward scroll
// - Stable unpinned state: once unpinned, scroll events never automatically re-pin (only explicit toEnd(), follow(true), or resetKey change re-pins)
// - Browser shrink-clamp protection and native overflow-anchor growth guard
// - Compositor-thread upward scroll detection (readerAlreadyLeft)
// - rAF-coalesced bottom following (followLater) with automatic cancellation on unpin / reset / unmount
// - Programmatic scroll echo suppression (setScroll / syncPosition / glideTo)
// - Single ResizeObserver that ONLY auto-follows when pinned (atEnd.current)
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  isScrollbarPress,
  leavesOnKey,
  leavesOnScroll,
  leavesOnTouch,
  leavesOnWheel,
  SCROLLBAR_DEAD_ZONE,
  TOUCH_INTENT,
} from "./disclosure";
import { glide } from "../views/chat/glide";
import { scrollBehavior } from "../ui/stream/motion";

const WRITE_DEAD_ZONE = 1;
type RestingMode = "pinned" | "reading";
type ScrollMode = RestingMode | { kind: "loading-earlier"; resume: RestingMode };

export interface StickToBottomOptions {
  /** Resets pin state and cancels pending rAF/glide whenever the active conversation changes. */
  resetKey: string;
  /** Whether the list starts pinned to its newest end on reset (default true). */
  initialPinned?: boolean | (() => boolean);
  /** Observe scroller + inner content resizes and follow ONLY while pinned (default true). */
  observeResize?: boolean;
  /** Return true when an inner nested scroller (e.g. folded message) owns the wheel/touch gesture. */
  ignoreGesture?: (target: EventTarget | null, scroller: HTMLDivElement, deltaY: number) => boolean;
  /** Return true to suppress compositor-left detection (e.g. during ChatView initial snap). */
  suppressLeave?: () => boolean;
  /** Return true to defer followLater (e.g. while preserving an older-page prepend anchor or landing/disclosure). */
  suspendFollow?: () => boolean;
  /** Optional custom resize handler (e.g. ChatView landing/disclosure row hold); return true to consume the event. */
  onResize?: (el: HTMLDivElement, setScroll: (el: HTMLDivElement, top: number) => void) => boolean | void;
  /** Called synchronously inside the reset useLayoutEffect before initial pin state is applied. */
  onReset?: () => void;
  /** Called whenever follow(on) changes pin state. */
  onFollowChange?: (on: boolean) => void;
  /** Called when an onScroll event matches a recent programmatic scrollTop write. */
  onProgrammaticScroll?: () => void;
  /** Called when a user scroll gesture (wheel/touch/key/scroll) occurs. */
  onUserScroll?: () => void;
  /** Called at the end of every non-programmatic, non-shrink-clamped onScroll event. */
  onAfterScroll?: (el: HTMLDivElement, info: { top: number; atEnd: boolean }) => void;
}

export function useStickToBottom(opts: StickToBottomOptions) {
  const { resetKey, initialPinned = true, observeResize = true } = opts;
  const optsRef = useRef(opts);
  optsRef.current = opts;

  const scroller = useRef<HTMLDivElement | null>(null);
  const [scrollEl, setScrollEl] = useState<HTMLDivElement | null>(null);
  const scrollRef = useCallback((el: HTMLDivElement | null) => {
    scroller.current = el;
    setScrollEl((cur) => (cur === el ? cur : el));
  }, []);

  const resolveInitialPinned = () => {
    const v = optsRef.current.initialPinned ?? true;
    return typeof v === "function" ? v() : v;
  };

  const mode = useRef<ScrollMode>((typeof initialPinned === "function" ? initialPinned() : initialPinned) ? "pinned" : "reading");
  const [atEnd] = useState(() => ({ get current() { return mode.current === "pinned"; } }));
  const [away, setAway] = useState(() => !atEnd.current);
  const [newSince, setNewSince] = useState(false);

  const lastTop = useRef(0);
  const lastHeight = useRef(0);
  const lastMaxTop = useRef(0);
  const progTop = useRef<number | null>(null);
  const clampedTop = useRef<number | null>(null);
  const dragging = useRef(false);
  const followRaf = useRef(0);
  const gliding = useRef<(() => void) | null>(null);
  const userScrollSeq = useRef(0);
  const cushionPx = useRef(0);

  const setCushion = (el: HTMLDivElement | null, px: number) => {
    if (cushionPx.current === px) return;
    cushionPx.current = px;
    if (el) {
      el.style.paddingBottom = px ? `${px}px` : "";
      // Padding also raises the sticky bottom edge. Offset it for actions in the
      // transcript, or they jump a frame later when new content absorbs the cushion.
      el.style.setProperty("--chat-sticky-bottom", px ? `${-px}px` : "");
    }
  };

  const recordPosition = useCallback((el: HTMLDivElement) => {
    const top = el.scrollTop;
    const height = el.scrollHeight;
    const maxTop = Math.max(0, height - el.clientHeight);
    lastTop.current = top;
    lastHeight.current = height;
    lastMaxTop.current = maxTop;
  }, []);

  const stopFollow = useCallback(() => {
    if (!followRaf.current) return;
    cancelAnimationFrame(followRaf.current);
    followRaf.current = 0;
  }, []);

  const stopGlide = useCallback(() => {
    gliding.current?.();
    gliding.current = null;
  }, []);

  useEffect(() => () => {
    stopFollow();
    stopGlide();
  }, [stopFollow, stopGlide]);

  const setScroll = useCallback((el: HTMLDivElement, top: number) => {
    const target = Math.max(0, Math.min(top, el.scrollHeight - el.clientHeight));
    if (Math.abs(target - el.scrollTop) > WRITE_DEAD_ZONE) el.scrollTop = target;
    recordPosition(el);
    progTop.current = el.scrollTop;
    clampedTop.current = null;
  }, [recordPosition]);

  const syncPosition = useCallback((el?: HTMLDivElement | null) => {
    const target = el ?? scroller.current;
    if (!target) return;
    recordPosition(target);
    progTop.current = target.scrollTop;
    clampedTop.current = null;
  }, [recordPosition]);

  const glideTo = useCallback((aim: () => number) => {
    const sc = scroller.current;
    stopGlide();
    if (!sc) return;
    if (scrollBehavior() === "auto") setScroll(sc, aim());
    else {
      // glide already re-aims every frame. Native anchoring when a skipped segment shrinks
      // can otherwise move scrollTop a second time and be mistaken for an upward gesture.
      const anchor = sc.style.overflowAnchor;
      sc.style.overflowAnchor = "none";
      const finish = () => {
        sc.style.overflowAnchor = anchor;
        gliding.current = null;
      };
      const cancel = glide(sc.scrollTop, aim, finish, (top) => setScroll(sc, top));
      gliding.current = () => { cancel(); finish(); };
    }
  }, [stopGlide, setScroll]);

  const beginEarlier = useCallback(() => {
    stopFollow();
    stopGlide();
    const page = { kind: "loading-earlier" as const, resume: typeof mode.current === "string" ? mode.current : mode.current.resume };
    mode.current = page;
    return () => {
      if (mode.current === page) mode.current = page.resume;
    };
  }, [stopFollow, stopGlide]);

  const follow = useCallback((on: boolean) => {
    mode.current = on ? "pinned" : "reading";
    setAway(!on);
    if (on) {
      setCushion(scroller.current, 0);
      setNewSince(false);
    } else {
      stopFollow();
      if (scroller.current) recordPosition(scroller.current);
    }
    optsRef.current.onFollowChange?.(on);
  }, [stopFollow, recordPosition]);

  const keepPlace = useCallback((el: HTMLDivElement, prevTop?: number): boolean => {
    if (atEnd.current) {
      setCushion(el, 0);
      return false;
    }
    if (gliding.current || dragging.current || optsRef.current.suppressLeave?.() || optsRef.current.suspendFollow?.()) return false;
    const cur = cushionPx.current;
    const maxNow = Math.max(0, el.scrollHeight - el.clientHeight);
    const target = prevTop ?? lastTop.current;
    const clamped = target > maxNow + WRITE_DEAD_ZONE && maxNow - el.scrollTop <= SCROLLBAR_DEAD_ZONE;
    const need = clamped || cur > 0 ? Math.max(0, Math.ceil((clamped ? target : el.scrollTop) - Math.max(0, maxNow - cur))) : 0;
    setCushion(el, need);
    if (clamped && need > 0) {
      setScroll(el, target);
      return true;
    }
    if (need !== cur) recordPosition(el);
    return false;
  }, [atEnd, recordPosition, setScroll]);

  const scrollByUser = useCallback((delta: number) => {
    const el = scroller.current;
    if (!el || !delta || (delta > 0 && atEnd.current)) return;
    stopGlide();
    userScrollSeq.current++;
    optsRef.current.onUserScroll?.();
    follow(false);
    setScroll(el, el.scrollTop + delta);
    optsRef.current.onAfterScroll?.(el, { top: el.scrollTop, atEnd: false });
  }, [atEnd, follow, setScroll, stopGlide]);

  const markNew = useCallback(() => {
    if (!atEnd.current) setNewSince(true);
  }, []);

  const syncShrinkClamp = useCallback((el: HTMLDivElement) => {
    if (!atEnd.current || dragging.current) return false;
    const maxTop = Math.max(0, el.scrollHeight - el.clientHeight);
    const gap = Math.max(0, maxTop - el.scrollTop);
    if (maxTop < lastMaxTop.current && el.scrollTop < lastTop.current - SCROLLBAR_DEAD_ZONE && gap <= SCROLLBAR_DEAD_ZONE) {
      recordPosition(el);
      clampedTop.current = el.scrollTop;
      return true;
    }
    return false;
  }, [recordPosition]);

  const readerAlreadyLeft = useCallback((el: HTMLDivElement) => {
    if (optsRef.current.suppressLeave?.()) return false;
    // Compositor-thread upward scroll can lower scrollTop before onScroll fires; never yank it back down.
    // Ignore browser scrollTop clamping when scrollable height shrinks while still pinned at the bottom:
    // both exact clamping (gap <= dead zone) and same-frame card collapse + streaming growth before onScroll arrives.
    if (syncShrinkClamp(el)) return false;
    const maxTop = Math.max(0, el.scrollHeight - el.clientHeight);
    const gap = Math.max(0, maxTop - el.scrollTop);
    if (el.scrollTop < lastTop.current - SCROLLBAR_DEAD_ZONE && gap > SCROLLBAR_DEAD_ZONE) {
      if (!dragging.current && lastMaxTop.current - lastTop.current <= SCROLLBAR_DEAD_ZONE && maxTop < lastMaxTop.current - SCROLLBAR_DEAD_ZONE) {
        recordPosition(el);
        clampedTop.current = el.scrollTop;
        return false;
      }
      follow(false);
      return true;
    }
    return false;
  }, [follow, recordPosition, syncShrinkClamp]);

  /** Whether scrollTop moved away from the last recorded position without going through setScroll. */
  const hasUnobservedMove = useCallback((el: HTMLDivElement) => {
    return Math.abs(el.scrollTop - lastTop.current) > SCROLLBAR_DEAD_ZONE;
  }, []);

  const followLater = useCallback(() => {
    if (followRaf.current) return;
    followRaf.current = requestAnimationFrame(() => {
      followRaf.current = 0;
      const el = scroller.current;
      if (!el || !atEnd.current || gliding.current || optsRef.current.suspendFollow?.()) return;
      if (readerAlreadyLeft(el)) return;
      if (el.scrollHeight - el.scrollTop - el.clientHeight > WRITE_DEAD_ZONE) {
        setScroll(el, el.scrollHeight);
      } else {
        recordPosition(el);
      }
    });
  }, [readerAlreadyLeft, setScroll, recordPosition]);

  const toEnd = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    stopFollow();
    follow(true);
    glideTo(() => el.scrollHeight - el.clientHeight);
  }, [stopFollow, follow, glideTo]);

  // Runs in useLayoutEffect BEFORE caller scroll-sync layout effects so conversation switches never wipe
  // lastTop/lastHeight after initial positioning.
  useLayoutEffect(() => {
    stopFollow();
    stopGlide();
    const sc = scroller.current;
    setCushion(sc, 0);
    if (sc) {
      recordPosition(sc);
    } else {
      lastTop.current = 0;
      lastHeight.current = 0;
      lastMaxTop.current = 0;
    }
    progTop.current = null;
    clampedTop.current = null;
    optsRef.current.onReset?.();
    follow(resolveInitialPinned());
  }, [resetKey, follow, stopFollow, stopGlide, recordPosition]);

  useEffect(() => {
    if (!observeResize || !scrollEl || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      const el = scroller.current;
      if (!el || gliding.current || keepPlace(el) || optsRef.current.onResize?.(el, setScroll) === true) return;
      if (atEnd.current) {
        syncShrinkClamp(el);
        if (!optsRef.current.suspendFollow?.()) followLater();
      }
    });
    ro.observe(scrollEl);
    const inner = scrollEl.firstElementChild;
    if (inner) ro.observe(inner, { box: "border-box" });
    return () => ro.disconnect();
  }, [observeResize, scrollEl, followLater, keepPlace, setScroll, syncShrinkClamp]);

  useEffect(() => {
    const sc = scrollEl;
    if (!sc) return;
    const size = () => ({ scrollHeight: sc.scrollHeight, clientHeight: sc.clientHeight });
    const leave = () => {
      userScrollSeq.current++;
      optsRef.current.onUserScroll?.();
      stopGlide();
      if (mode.current !== "reading") follow(false);
    };
    // Avoid reading scrollHeight/clientHeight on every wheel/touchmove while already unpinned (prevents forced layout).
    const wheel = (e: WheelEvent) => {
      if (e.deltaY >= 0 || Math.abs(e.deltaY) < Math.abs(e.deltaX)) return;
      if (optsRef.current.ignoreGesture?.(e.target, sc, e.deltaY)) return;
      if (!atEnd.current) {
        leave();
        return;
      }
      if (leavesOnWheel({ deltaX: e.deltaX, deltaY: e.deltaY, ...size() })) leave();
    };
    let startY: number | null = null;
    const touchStart = (e: TouchEvent) => (startY = e.touches[0]?.clientY ?? null);
    const touchMove = (e: TouchEvent) => {
      const y = e.touches[0]?.clientY;
      if (startY === null || y === undefined) return;
      if (y < startY) startY = y;
      if (y - startY <= TOUCH_INTENT) return;
      if (optsRef.current.ignoreGesture?.(e.target, sc, startY - y)) return;
      if (!atEnd.current) {
        leave();
        return;
      }
      if (leavesOnTouch({ startY, y, ...size() })) leave();
    };
    const key = (e: KeyboardEvent) => {
      const target = e.target instanceof Element ? e.target : null;
      if (target?.closest("input, textarea, [contenteditable=true]")) return;
      if (!atEnd.current) {
        if (leavesOnKey({ key: e.key, shiftKey: e.shiftKey, scrollHeight: 2, clientHeight: 0 })) leave();
        return;
      }
      if (leavesOnKey({ key: e.key, shiftKey: e.shiftKey, ...size() })) leave();
    };
    const down = (e: PointerEvent) => (dragging.current = isScrollbarPress({ targetIsView: e.target === sc }));
    const up = () => (dragging.current = false);
    sc.addEventListener("wheel", wheel, { passive: true });
    sc.addEventListener("touchstart", touchStart, { passive: true });
    sc.addEventListener("touchmove", touchMove, { passive: true });
    sc.addEventListener("pointerdown", down);
    window.addEventListener("pointerup", up);
    window.addEventListener("keydown", key);
    return () => {
      sc.removeEventListener("wheel", wheel);
      sc.removeEventListener("touchstart", touchStart);
      sc.removeEventListener("touchmove", touchMove);
      sc.removeEventListener("pointerdown", down);
      window.removeEventListener("pointerup", up);
      window.removeEventListener("keydown", key);
    };
  }, [follow, scrollEl, stopGlide]);

  const onScroll = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    const top = el.scrollTop;
    const height = el.scrollHeight;
    const maxTop = Math.max(0, height - el.clientHeight);
    const gap = Math.max(0, maxTop - top);
    const delta = top - lastTop.current;
    const heightDelta = height - lastHeight.current;
    const maxDelta = maxTop - lastMaxTop.current;
    const prevTop = lastTop.current;
    const prevGap = lastMaxTop.current - prevTop;
    if (maxDelta < -WRITE_DEAD_ZONE && keepPlace(el, prevTop)) return;
    lastTop.current = top;
    lastHeight.current = height;
    lastMaxTop.current = maxTop;
    if (progTop.current !== null && Math.abs(top - progTop.current) <= 1.5 && Math.abs(delta) <= 1.5) {
      progTop.current = null;
      clampedTop.current = null;
      optsRef.current.onProgrammaticScroll?.();
      return;
    }
    progTop.current = null;
    if (clampedTop.current !== null && Math.abs(top - clampedTop.current) <= 1.5 && Math.abs(delta) <= 1.5) {
      clampedTop.current = null;
      if (atEnd.current && gap > WRITE_DEAD_ZONE && !gliding.current && !optsRef.current.suspendFollow?.()) followLater();
      return;
    }
    clampedTop.current = null;
    const clampedByShrink = !dragging.current && maxDelta < -SCROLLBAR_DEAD_ZONE && delta < 0 && (
      (delta >= maxDelta - 2 && gap <= SCROLLBAR_DEAD_ZONE)
      || (prevGap <= SCROLLBAR_DEAD_ZONE && delta < -SCROLLBAR_DEAD_ZONE)
    );
    if (atEnd.current && clampedByShrink) {
      if (gap > WRITE_DEAD_ZONE && !gliding.current && !optsRef.current.suspendFollow?.()) followLater();
      return;
    }
    // Native overflow-anchor compensation increases scrollTop by up to heightDelta (even when simultaneous
    // bottom growth or slight upward scrolling makes delta < heightDelta).
    const anchoredByGrow = heightDelta > SCROLLBAR_DEAD_ZONE && delta > 0 && delta <= heightDelta + SCROLLBAR_DEAD_ZONE;
    const userMoved = !anchoredByGrow && Math.abs(delta) > SCROLLBAR_DEAD_ZONE;
    if (userMoved) {
      userScrollSeq.current++;
      optsRef.current.onUserScroll?.();
    }
    if (gliding.current && delta < -SCROLLBAR_DEAD_ZONE) {
      stopGlide();
      follow(false);
    }
    if (atEnd.current && !gliding.current && leavesOnScroll({ gap, delta, dragging: dragging.current, followingPending: followRaf.current !== 0 })) {
      follow(false);
    }
    if (cushionPx.current > 0) keepPlace(el);
    optsRef.current.onAfterScroll?.(el, { top, atEnd: atEnd.current });
  }, [follow, followLater, keepPlace, stopGlide]);

  return {
    scroller,
    scrollEl,
    scrollRef,
    keepPlace,
    scrollByUser,
    atEnd,
    away,
    newSince,
    gliding,
    userScrollSeq,
    follow,
    beginEarlier,
    markNew,
    setScroll,
    syncPosition,
    glideTo,
    readerAlreadyLeft,
    hasUnobservedMove,
    followLater,
    stopFollow,
    stopGlide,
    toEnd,
    onScroll,
  };
}
