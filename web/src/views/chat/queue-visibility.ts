// Suppresses the 1-frame QueueStrip flash on idle sends while keeping real busy-turn queueing immediate.
// Claude Code emits command_lifecycle "queued" ~1 ms after receiving a user message even on an idle chat,
// then clears it with "started" a few milliseconds later (server/internal/node/assistant_queue.go).
import { useEffect, useRef, useState } from "react";
import { sameMessage } from "../../lib/queue";

/** How long a single queued message from an idle send must remain queued before QueueStrip mounts. */
export const TRANSIENT_QUEUE_DELAY_MS = 350;

export interface QueueDecisionInput {
  queued: readonly string[];
  relayed: number;
  /** True when the session was already executing an earlier turn (working, streaming, or awaiting reply). */
  turnAlreadyRunning: boolean;
  /** Texts of messages recently sent while the chat was idle. */
  idleSendTexts: readonly string[];
  /** True when the queue panel was already confirmed visible for this chat (prevents flicker on shrink/edit). */
  alreadyVisible?: boolean;
}

/** Pure decision: whether QueueStrip should appear immediately without waiting for the transient-queue debounce. */
export function shouldShowQueueImmediately({
  queued,
  relayed,
  turnAlreadyRunning,
  idleSendTexts,
  alreadyVisible = false,
}: QueueDecisionInput): boolean {
  if (queued.length === 0) return false;
  // Once a queue has been confirmed real and shown, keep showing it across shrinks/edits until it empties.
  if (alreadyVisible) return true;
  // Relayed messages from other chats or 2+ queued messages are always a real queue.
  if (relayed > 0 || queued.length > 1) return true;
  const only = queued[0];
  // A single queued item matching a recent idle send must persist past the debounce window.
  if (idleSendTexts.some((text) => sameMessage(only, text))) return false;
  // A turn was already running before this message arrived: show QueueStrip immediately.
  return turnAlreadyRunning;
}

export interface StableQueueInput {
  chatKey: string;
  queued: readonly string[];
  relayed: number;
  /** Current session/turn working signal (state === "working" || streaming || awaiting). */
  working: boolean;
  /** Texts of messages recently sent while the chat was idle. */
  idleSendTexts: readonly string[];
}

/**
 * Returns whether QueueStrip should be shown for the current session queue.
 * - Immediately true when the queue was already confirmed visible, when the chat was already running
 *   or awaiting reply on an earlier turn, when 2+ items or relayed items are queued, or on initial mount
 *   with an existing queue.
 * - Debounced by TRANSIENT_QUEUE_DELAY_MS when a single item queues right after an idle send (or on an
 *   idle -> working+queued transition), so transient 1-50ms command_lifecycle handshakes never flash.
 */
export function useStableQueue({
  chatKey,
  queued,
  relayed,
  working,
  idleSendTexts,
}: StableQueueInput): boolean {
  const hasQueued = queued.length > 0;
  const queueSig = hasQueued ? `${chatKey}\u0000${queued.join("\u0000")}` : "";
  // Track whether the previously committed state for this chat was idle with an empty queue,
  // or already debouncing this exact single-item queue so unrelated re-renders cannot cut the timer short.
  const prevRef = useRef<{ chatKey: string; idleEmpty: boolean; wasShown: boolean; debouncingSig: string }>({
    chatKey,
    idleEmpty: false,
    wasShown: false,
    debouncingSig: "",
  });
  const sameChat = prevRef.current.chatKey === chatKey;
  const fromIdle = sameChat && (prevRef.current.idleEmpty || (queueSig !== "" && prevRef.current.debouncingSig === queueSig));
  const wasShown = sameChat && prevRef.current.wasShown;
  const turnAlreadyRunning = wasShown || (working && !fromIdle);

  const immediate = shouldShowQueueImmediately({
    queued,
    relayed,
    turnAlreadyRunning,
    idleSendTexts,
    alreadyVisible: wasShown,
  });

  const [debouncedSig, setDebouncedSig] = useState<string | null>(null);

  useEffect(() => {
    if (!hasQueued || immediate) {
      setDebouncedSig(null);
      return;
    }
    const timer = window.setTimeout(() => setDebouncedSig(queueSig), TRANSIENT_QUEUE_DELAY_MS);
    return () => window.clearTimeout(timer);
  }, [hasQueued, immediate, queueSig]);

  const visible = hasQueued && (immediate || debouncedSig === queueSig);

  useEffect(() => {
    prevRef.current = {
      chatKey,
      idleEmpty: !hasQueued && !working,
      wasShown: visible,
      debouncingSig: hasQueued && !visible ? queueSig : "",
    };
  }, [chatKey, hasQueued, working, visible, queueSig]);

  return visible;
}
