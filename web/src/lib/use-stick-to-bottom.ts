// Unified stick-to-bottom scroll state machine shared by ALL conversation views
// (ChatView, ConnectorThread, AgentsView, LarkThread).
//
// Single source of truth for:
// - 80 px bottom pin threshold (PIN_THRESHOLD)
// - Immediate unpin on upward wheel / touch / key (incl. Shift+Space) / scrollbar drag / upward scroll
// - Re-pin dead zone (> SCROLLBAR_DEAD_ZONE downward movement into the 80 px bottom zone)
// - Browser shrink-clamp protection (requires gap <= SCROLLBAR_DEAD_ZONE) and native overflow-anchor growth guard
// - Compositor-thread upward scroll detection (readerAlreadyLeft)
// - rAF-coalesced bottom following (followLater) with automatic cancellation on unpin / reset / unmount
// - Programmatic scroll echo suppression (setScroll / syncPosition / glideTo)
// - Single ResizeObserver that ONLY auto-follows when pinned (atEnd.current)
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  followsAgain,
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
  /** Return true to suppress automatic re-pin on scroll (e.g. during an active disclosure or jump). */
  suppressRepin?: () => boolean;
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

  const atEnd = useRef(typeof initialPinned === "function" ? initialPinned() : initialPinned);
  const [away, setAway] = useState(() => !atEnd.current);
  const [newSince, setNewSince] = useState(false);

  const lastTop = useRef(0);
  const lastHeight = useRef(0);
  const lastGap = useRef(0);
  const progTop = useRef<number | null>(null);
  const dragging = useRef(false);
  const followRaf = useRef(0);
  const gliding = useRef<(() => void) | null>(null);
  const userScrollSeq = useRef(0);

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
    el.scrollTop = top;
    lastTop.current = progTop.current = el.scrollTop;
    lastHeight.current = el.scrollHeight;
    lastGap.current = el.scrollHeight - el.scrollTop - el.clientHeight;
  }, []);

  const syncPosition = useCallback((el?: HTMLDivElement | null) => {
    const target = el ?? scroller.current;
    if (!target) return;
    lastTop.current = progTop.current = target.scrollTop;
    lastHeight.current = target.scrollHeight;
    lastGap.current = target.scrollHeight - target.scrollTop - target.clientHeight;
  }, []);

  const glideTo = useCallback((aim: () => number) => {
    const sc = scroller.current;
    stopGlide();
    if (!sc) return;
    const syncProg = () => {
      if (scroller.current) {
        lastTop.current = progTop.current = scroller.current.scrollTop;
        lastHeight.current = scroller.current.scrollHeight;
        lastGap.current = scroller.current.scrollHeight - scroller.current.scrollTop - scroller.current.clientHeight;
      }
    };
    if (scrollBehavior() === "auto") setScroll(sc, aim());
    else gliding.current = glide(sc, aim, () => {
      gliding.current = null;
      syncProg();
    }, syncProg);
  }, [stopGlide, setScroll]);

  const follow = useCallback((on: boolean) => {
    atEnd.current = on;
    setAway(!on);
    if (on) {
      setNewSince(false);
    } else {
      stopFollow();
      if (scroller.current) {
        lastTop.current = scroller.current.scrollTop;
        lastHeight.current = scroller.current.scrollHeight;
        lastGap.current = scroller.current.scrollHeight - scroller.current.scrollTop - scroller.current.clientHeight;
      }
    }
    optsRef.current.onFollowChange?.(on);
  }, [stopFollow]);

  const markNew = useCallback(() => {
    if (!atEnd.current) setNewSince(true);
  }, []);

  const readerAlreadyLeft = useCallback((el: HTMLDivElement) => {
    if (optsRef.current.suppressLeave?.()) return false;
    // Compositor-thread upward scroll can lower scrollTop before onScroll fires; never yank it back down.
    // Ignore browser scrollTop clamping when scrollHeight shrinks while still pinned at the bottom (gap <= dead zone).
    const gap = el.scrollHeight - el.scrollTop - el.clientHeight;
    if (el.scrollTop < lastTop.current - SCROLLBAR_DEAD_ZONE && gap > SCROLLBAR_DEAD_ZONE) {
      follow(false);
      return true;
    }
    return false;
  }, [follow]);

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
      if (el.scrollHeight - el.scrollTop - el.clientHeight > 0.5) {
        setScroll(el, el.scrollHeight);
      } else {
        lastTop.current = el.scrollTop;
        lastHeight.current = el.scrollHeight;
        lastGap.current = el.scrollHeight - el.scrollTop - el.clientHeight;
      }
    });
  }, [readerAlreadyLeft, setScroll]);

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
    lastTop.current = sc?.scrollTop ?? 0;
    lastHeight.current = sc?.scrollHeight ?? 0;
    lastGap.current = sc ? sc.scrollHeight - sc.scrollTop - sc.clientHeight : 0;
    progTop.current = null;
    optsRef.current.onReset?.();
    follow(resolveInitialPinned());
  }, [resetKey, follow, stopFollow, stopGlide]);

  useEffect(() => {
    if (!observeResize || !scrollEl || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      const el = scroller.current;
      if (!el || gliding.current) return;
      if (optsRef.current.onResize?.(el, setScroll) === true) return;
      if (atEnd.current && !optsRef.current.suspendFollow?.()) followLater();
    });
    ro.observe(scrollEl);
    const inner = scrollEl.firstElementChild;
    if (inner) ro.observe(inner);
    return () => ro.disconnect();
  }, [observeResize, scrollEl, followLater, setScroll]);

  useEffect(() => {
    const sc = scrollEl;
    if (!sc) return;
    const size = () => ({ scrollHeight: sc.scrollHeight, clientHeight: sc.clientHeight });
    const leave = () => {
      userScrollSeq.current++;
      optsRef.current.onUserScroll?.();
      stopGlide();
      if (atEnd.current) follow(false);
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
      if (startY === null || y === undefined || y - startY <= TOUCH_INTENT) return;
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
    const gap = height - top - el.clientHeight;
    const delta = top - lastTop.current;
    const heightDelta = height - lastHeight.current;
    const prevGap = lastGap.current;
    lastTop.current = top;
    lastHeight.current = height;
    lastGap.current = gap;
    if (progTop.current !== null && Math.abs(top - progTop.current) <= 1.5 && Math.abs(delta) <= 1.5) {
      progTop.current = null;
      optsRef.current.onProgrammaticScroll?.();
      return;
    }
    progTop.current = null;
    const clampedByShrink = heightDelta < -SCROLLBAR_DEAD_ZONE && delta < 0 && delta >= heightDelta - 2 && gap <= SCROLLBAR_DEAD_ZONE && !dragging.current;
    if (atEnd.current && clampedByShrink) return;
    // Native overflow-anchor compensation increases scrollTop by up to heightDelta (even when simultaneous
    // bottom growth or slight upward scrolling makes delta < heightDelta), so gap does not shrink toward the bottom.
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
    const closedGap = prevGap - gap > SCROLLBAR_DEAD_ZONE;
    if (atEnd.current) {
      if (!gliding.current && leavesOnScroll({ gap, delta, dragging: dragging.current, followingPending: followRaf.current !== 0 })) {
        follow(false);
      }
    } else if (!optsRef.current.suppressRepin?.() && !anchoredByGrow && closedGap && followsAgain({ gap, delta })) {
      follow(true);
    }
    optsRef.current.onAfterScroll?.(el, { top, atEnd: atEnd.current });
  }, [follow, stopGlide]);

  return {
    scroller,
    scrollEl,
    scrollRef,
    atEnd,
    away,
    newSince,
    gliding,
    userScrollSeq,
    follow,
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
