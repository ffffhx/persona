import { memo } from "react";
import { t } from "../../i18n";
import { parseQueued } from "../../lib/queue";
import type { Session } from "../../lib/types";
import { Icon } from "../../ui/icons";
import { UserBubble } from "./SegmentView";

// Positions come only from the ordered server queue. Relays stay in the separate, read-only
// section of QueuePanel. Never attach a badge to a matching historical or optimistic bubble.
export const QueuedMessages = memo(function QueuedMessages({ session }: { session: Session }) {
  const queued = session.queued ?? [];
  const own = Math.max(0, queued.length - Math.max(0, session.queued_relayed ?? 0));
  if (!own) return null;
  return <div className="flex min-w-0 flex-col gap-2.5" data-queued-messages>
    {queued.slice(0, own).map((raw, index) => {
      const parts = parseQueued(raw);
      const msg = { ...parts, id: `queued:${index}`, images: [], text: parts.text || (!parts.contexts.length && !parts.files.length && !parts.photos.length ? t("chat-workgroup.attachment") : "") };
      return <div key={index}>
        <UserBubble msg={msg} mid={session.machine_id} sid={session.session_id} starting />
        <div data-queued-ahead={index + 1} className="live-badge"><Icon name="clock" size={14} />{t("chat-workgroup.ahead", { n: index + 1 })}</div>
      </div>;
    })}
  </div>;
});
