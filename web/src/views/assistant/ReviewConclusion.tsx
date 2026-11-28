// Lazy-loaded inline conclusion renderer for pending-review cards (Tasks.tsx, Brief.tsx): keeps conclusion extraction
// and link rendering out of the first-screen App chunk while rendering synchronously once the tray/card opens.
import { useId, useState } from "react";
import { t } from "../../i18n";
import { conversationPage } from "../../lib/conversation-page";
import { askRow, useFeed, type BriefRow, type FeedItem } from "../../lib/feed";
import { openAgent } from "../../lib/handoff";
import { extractReviewConclusion, type ReviewConclusion, type ReviewConclusionLink } from "../../lib/review-conclusion";
import { href, navigate, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

function ConclusionLinkChip({ link }: { link: ReviewConclusionLink }) {
  const chipClass = "inline-flex items-center gap-1 rounded-full bg-surface px-2 py-0.5 text-[11.5px] font-medium text-accent shadow-hairline hover:underline";
  if (link.conversation) {
    const conv = link.conversation;
    const route: Route = conv.kind === "agent"
      ? { name: "session", mid: conv.mid, sid: conv.sid }
      : conversationPage(conv.sid, undefined, conv.manager);
    return (
      <a
        href={href(route)}
        title={link.title}
        data-conclusion-link="conversation"
        onClick={(e) => {
          if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
          e.preventDefault();
          if (conv.kind === "agent") openAgent(conv.mid, conv.sid);
          else navigate(route);
        }}
        className={chipClass}
      >
        <Icon name="chat" size={11} className="shrink-0" />
        <span>{link.label}</span>
      </a>
    );
  }
  if (!link.url) return null;
  return (
    <a
      href={link.url}
      target="_blank"
      rel="noreferrer noopener"
      title={link.title ?? link.url}
      data-conclusion-link={link.kind}
      className={chipClass}
    >
      <Icon name={link.kind === "pr" ? "git" : "external"} size={11} className="shrink-0" />
      <span className="max-w-[180px] truncate">{link.label}</span>
    </a>
  );
}

/** CSS line clamp for collapsed preview lines: keeps total visible height <= 3 lines and NEVER clamps when
 *  collapsible is false (avoiding silent truncation without an Expand button). */
function collapsedClamp(collapsed: boolean, count: number, index: number): string {
  if (!collapsed) return "";
  if (count <= 1) return "line-clamp-3";
  if (count === 2) return index === 0 ? "line-clamp-2" : "line-clamp-1";
  return "line-clamp-1";
}

export function ReviewConclusionBlock({ conclusion, showEmpty = true }: { conclusion: ReviewConclusion; showEmpty?: boolean }) {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const collapsed = conclusion.collapsible && !expanded;
  const shownLines = expanded ? conclusion.lines : conclusion.previewLines;
  const hasBody = shownLines.length > 0;
  const hasEmpty = showEmpty && conclusion.empty;
  const hasLinks = conclusion.links.length > 0;
  if (!hasBody && !hasEmpty && !hasLinks) return null;
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      {hasBody && (
        <div
          id={bodyId}
          data-testid="review-conclusion"
          data-conclusion-collapsed={collapsed ? "true" : "false"}
          className="flex min-w-0 flex-col gap-1 rounded-control bg-inset/70 px-2.5 py-2 text-xs leading-relaxed select-text [overflow-wrap:anywhere]"
        >
          {shownLines.map((line, i) => (
            <p
              key={`${line.kind}-${i}`}
              data-conclusion-line={line.kind}
              className={cx(
                line.kind === "caveat" ? "text-attention" : line.kind === "evidence" ? "text-ink-2" : "text-ink",
                collapsedClamp(collapsed, shownLines.length, i),
              )}
            >
              {line.text}
            </p>
          ))}
          {conclusion.collapsible && (
            <button
              type="button"
              data-testid="conclusion-expand-toggle"
              aria-expanded={expanded}
              aria-controls={bodyId}
              onClick={() => setExpanded((v) => !v)}
              className="touch-hit mt-0.5 inline-flex w-fit items-center gap-1 text-xs font-medium text-accent hover:underline"
            >
              {t(expanded ? "assistant-tasks.summary_collapse" : "assistant-brief.conclusion_expand")}
            </button>
          )}
        </div>
      )}
      {!hasBody && hasEmpty && (
        <div data-testid="review-conclusion-empty" className="text-xs text-ink-3">
          {t("assistant-brief.no_conclusion")}
        </div>
      )}
      {hasLinks && (
        <div data-testid="review-conclusion-links" className="flex flex-wrap items-center gap-1.5">
          {conclusion.links.map((link, i) => (
            <ConclusionLinkChip key={`${link.kind}-${link.url ?? link.conversation?.sid ?? i}`} link={link} />
          ))}
        </div>
      )}
    </div>
  );
}

export type ReviewConclusionSlotProps =
  | {
    mode: "block";
    todo?: Todo;
    row?: Pick<BriefRow, "id" | "verdict" | "detail" | "link" | "outcome" | "recommend">;
    feed?: readonly FeedItem[];
    showEmpty?: boolean;
  }
  | {
    mode: "folded";
    todo: Todo;
    ask: TodoAsk;
    feed?: readonly FeedItem[];
    fallback: string;
  };

export default function ReviewConclusionSlot(props: ReviewConclusionSlotProps) {
  const rowId = props.mode === "block" && !props.todo ? props.row?.id : undefined;
  const storeTodo = useStore((s) => (rowId ? s.todos.find((item) => item.id === rowId) : undefined));
  const liveTodo = props.todo ?? storeTodo;
  const origin = !props.feed ? liveTodo?.origin : undefined;
  const storeFeed = useFeed((s) => (origin ? s.feeds[origin] : undefined));
  const liveFeed = props.feed ?? storeFeed;

  if (props.mode === "folded") {
    const conclusion = extractReviewConclusion({ todo: props.todo, row: askRow(props.todo, props.ask), feed: liveFeed });
    const text = conclusion.oneLine ?? (conclusion.empty ? t("assistant-brief.no_conclusion") : props.fallback);
    return <>{text}</>;
  }

  const conclusion = extractReviewConclusion({ todo: liveTodo, row: props.row, feed: liveFeed });
  return <ReviewConclusionBlock conclusion={conclusion} showEmpty={props.showEmpty ?? true} />;
}
