// The second confirmation of an outward send card (the hub's cardpolicy.SendReconfirmWindow): a card that sends
// something to other people in the owner's name carries `reconfirm_after`, and from that moment the hub refuses a
// single Allow (409 send_reconfirm_required) unless the answer carries `ack_stale`. Only the card itself collects
// that, after showing when it was drafted; no one-tap path (a row's quick answer, a notification's button) allows it.
// Deny and hand back are never held back. The hub measures from its own clock; this reads the field as shown.
import { timeOrNaN } from "./times";
import type { Interaction } from "./types";

/** The hub's 409 code for an Allow that needed the second confirmation; the card stays pending. */
export const SEND_RECONFIRM_REQUIRED = "send_reconfirm_required";

/** How long after the second confirmation appears a press on it is ignored: the confirming button takes Allow's place,
 *  so a double touch on Allow must not also confirm. */
export const SEND_RECONFIRM_SETTLE_MS = 600;

/** Whether the card's reconfirmation moment has passed by `now` (Interaction.NeedsSendReconfirm on the hub). */
export function sendNeedsReconfirm(ix: Pick<Interaction, "reconfirm_after">, now: number): boolean {
  return now >= timeOrNaN(ix.reconfirm_after);
}

/** How long the hub lets the card take a single Allow, in whole minutes (reconfirm_after − created_at): the hub owns
 *  the length, the card's notice only repeats it. 0 when either time is missing. */
export function sendReconfirmMinutes(ix: Pick<Interaction, "created_at" | "reconfirm_after">): number {
  const span = timeOrNaN(ix.reconfirm_after) - timeOrNaN(ix.created_at);
  return span > 0 ? Math.round(span / 60_000) : 0;
}
