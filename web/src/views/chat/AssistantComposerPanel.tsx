// Keep execution-catalog I/O, skill presentation, and assistant direction mentions off the base panel's idle path.
import { useCallback, useMemo, type ComponentProps } from "react";
import { t } from "../../i18n";
import { assistantDirectionConversations, resolveSidebarDirections } from "../../lib/direction-conversations";
import { directionLabel, useCachedDirectionNames } from "../../lib/direction-names";
import { forwardURL } from "../../lib/forward-block";
import { sameManager, useChosenManager, useShownManager } from "../../lib/manager-choice";
import { byPrefix } from "../../lib/mentions";
import { matchingSkills } from "../../lib/skill-mentions";
import { getSession, useStore } from "../../lib/store";
import type { AssistantInfo, Session } from "../../lib/types";
import { ComposerPanel, type MentionRow } from "./ComposerPanel";
import { SkillRow } from "./SkillRow";
import { SkillCatalogStatus } from "./SkillCatalogStatus";
import { useSkillCatalog } from "./useSkillCatalog";
import { SlashSkillEntry } from "./SlashSkillView";
import type { SlashPaletteInput } from "./SlashSkillView";

type MentionProps = ComponentProps<typeof ComposerPanel>;
type DirectionRow = Extract<MentionRow, { kind: "direction" }>;
type DirectionCandidate = { row: DirectionRow; search: string[] };
const NO_DIRECTIONS: DirectionCandidate[] = [];

function directionCandidates(
  assistant: AssistantInfo,
  live: readonly Session[],
  names: ReadonlyMap<string, string>,
  manager: string | undefined,
  self?: string,
): DirectionCandidate[] {
  const directions = resolveSidebarDirections({
    leaders: assistant.leaders ?? [],
    main: assistant.main,
    backgroundSupervisor: assistant.background_supervisor,
    conversations: assistantDirectionConversations(assistant.conversations, live, manager),
  });
  return directions.flatMap(({ id, conversation }): DirectionCandidate[] => {
    const mid = conversation.machine_id || assistant.machine_id;
    const sid = conversation.session_id;
    if (!mid || !sid || `${mid}/${sid}` === self) return [];
    const title = conversation.title?.trim() || "";
    const name = directionLabel(names, id, title || t("lib-format.untitled_session"));
    const attrs: Record<string, string> = {
      direction_id: id,
      session_id: sid,
      machine_id: mid,
      conversation_id: sid,
      ...(manager ? { manager } : {}),
    };
    return [{
      row: {
        kind: "direction",
        id: `direction:${id}`,
        name,
        detail: title === name ? "" : title,
        toContext: () => {
          const session = getSession(mid, sid) ?? conversation;
          const last = session?.last_text?.trim();
          const text = [t("chat-composerpanel.direction_context", { title: name })];
          if (last) text.push(t("lib-mentions.quote_last", { text: [...last].slice(0, 600).join("") }));
          return { kind: "context", title: name, url: forwardURL(mid, sid, ""), text: text.join("\n"), attrs };
        },
      },
      search: [name, title, id, sid].map((value) => value.toLowerCase()),
    }];
  });
}

/** The same intent-loaded catalog chunk serves the @ panel and the skill-aware / palette. */
export function AssistantComposerPanel(props: MentionProps | (SlashPaletteInput & { slash: true })) {
  if ("slash" in props) return <SlashSkillEntry {...props} />;
  return props.source?.directions ? <StoreDirectionsBridge {...props} scope={props.source.directions} /> : <AssistantMentionPanel {...props} />;
}

function StoreDirectionsBridge({ scope, ...props }: MentionProps & { scope: string | true }) {
  const shown = useShownManager();
  const chosen = useChosenManager();
  const profile = useStore((s) => (scope === true || sameManager(scope, shown) ? s.assistant : null));
  const live = useStore((s) => (profile ? s.sessions[profile.machine_id] : undefined));
  const names = useCachedDirectionNames();
  const self = props.source?.self;
  const manager = typeof scope === "string" ? scope : chosen ?? undefined;
  const candidates = useMemo(
    () => (profile ? directionCandidates(profile, live ?? [], names, manager, self) : NO_DIRECTIONS),
    [profile, live, names, manager, self],
  );
  const directionRows = useCallback((query: string): MentionRow[] => {
    const q = query.trim().toLowerCase();
    const hits = candidates.filter(({ search }) => search.some((value) => value.includes(q))).map(({ row }) => row);
    return byPrefix(hits, (row) => row.name, q);
  }, [candidates]);
  return <AssistantMentionPanel {...props} directions={{ rows: directionRows }} />;
}

function AssistantMentionPanel(props: MentionProps) {
  const source = props.source?.skills;
  const current = useSkillCatalog(source, props.machineId, props.source?.cwd);
  const rows = useCallback((query: string): MentionRow[] => matchingSkills(current.catalog?.skills ?? [], query).map((skill) => ({ kind: "skill", id: `skill:${skill.id}`, skill })), [current.catalog]);
  return (
    <ComposerPanel
      {...props}
      skills={source ? {
        rows,
        loading: current.status === "loading",
        status: <SkillCatalogStatus status={current.status} />,
        row: (skill, common) => <SkillRow key={skill.id} skill={skill} common={common} />,
      } : undefined}
    />
  );
}
