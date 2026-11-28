// Shared floating "New messages" / "Jump to bottom" pill for conversation views using useStickToBottom.
import { Icon } from "./icons";

export function PinnedJumpPill({ label, hasNew, onClick }: { label: string; hasNew?: boolean; onClick: () => void }) {
  return (
    <div aria-live="polite" className="absolute bottom-3 left-1/2 z-10 -translate-x-1/2" style={{ animation: "fade-up 150ms ease-out both" }}>
      <button
        type="button"
        onClick={onClick}
        aria-label={label}
        data-jump-pill
        data-new-messages={hasNew ? "true" : undefined}
        className="flex h-8 items-center gap-1.5 rounded-full border border-line bg-surface px-3 py-1.5 text-[12px] leading-none font-medium whitespace-nowrap text-ink-2 shadow-raised transition-colors duration-150 hover:bg-hover active:scale-[0.98]"
      >
        <Icon name="arrowDown" size={14} className="shrink-0" />
        <span className="translate-y-[0.5px]">{label}</span>
      </button>
    </div>
  );
}
