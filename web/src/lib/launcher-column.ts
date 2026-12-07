// The on-demand launcher column reuses the existing setup and family projection (#10249).
import { t } from "../i18n";
import { agentId, agentName } from "./agent-kind";
import { matches } from "./launcher-models";
import { panelSections, sameSetup, type SectionsInput, type PanelProvider, type PanelSection, type PanelRow } from "./model-panel";

/** Launcher-first projection. Preserve row setup and family rules without promoting models out of their launcher. */
export function launcherSections(
  input: Omit<SectionsInput, "view">,
): PanelSection[] {
  return input.providers.map((p) => launcherSection(input, p, ""));
}

type ColumnInput = Omit<SectionsInput, "view">;

function launcherSection(input: ColumnInput, provider: PanelProvider, query: string): PanelSection {
  return panelSections({
    ...input, promote: false, providers: [provider], view: { kind: "provider", provider: provider.id }, query,
  }).find((s) => s.kind === "provider") ?? { key: `provider:${provider.id}`, kind: "provider", provider, rows: [] };
}

export function agyVariant(p: PanelProvider) {
  if (p.engine !== "agy") return;
  switch (p.id) {
    case "agy-pro": return { name: "Pro", profile: "Pro", order: 0 };
    case "agy-ultra": return { name: "Ultra", profile: "Ultra", order: 1 };
    case "agy": return { name: t("ui-modelpanel.agy_default"), profile: "Pro", order: 2 };
  }
}

export interface AssistantLauncherGroup {
  key: string;
  engine: string;
  label: string;
  sections: PanelSection[];
}

/** Display title for an assistant engine group: AGY stays short, other engines use their canonical agent name. */
export function assistantEngineLabel(engine: string, label?: string): string {
  const id = agentId(engine);
  if (id === "agy") return "AGY";
  return agentName(id, label);
}

/** Group every assistant launcher by its engine, preserving wire IDs and each launcher's catalog order. */
export function assistantLauncherGroups(input: ColumnInput, current?: string): AssistantLauncherGroup[] {
  const priority = [current, ...input.recent.map((r) => r.provider)];
  const rank = (p: PanelProvider) => {
    const index = priority.indexOf(p.id);
    return index < 0 ? priority.length : index;
  };
  const groups = new Map<string, AssistantLauncherGroup>();
  const query = input.query.trim();
  const providers = [...input.providers].sort((a, b) => rank(a) - rank(b));
  const candidates = providers.map((p) => {
    const engine = agentId(p.engine);
    const label = assistantEngineLabel(engine, p.engineLabel);
    const variant = agyVariant(p);
    const searchTerms = [
      p.id,
      p.engine,
      label,
      ...(variant ? [variant.name, t("ui-modelpanel.agy_profile", { profile: variant.profile })] : []),
    ];
    const section = launcherSection(input, query ? { ...p, searchTerms } : p, query);
    const matched = matches([p.name, ...searchTerms], query) || section.rows.some((r) => r.kind !== "typed");
    return { section, matched, key: `engine:${engine}`, engine, label };
  });
  const hasMatch = query && candidates.some((c) => c.matched);
  for (const { section, matched, key, engine, label } of candidates) {
    if (query && !matched && (hasMatch || !section.rows.length)) continue;
    // A typed ID is a fallback only when no listed model or launcher matched.
    if (hasMatch) {
      section.rows = section.rows.filter((r) => r.kind !== "typed");
      // A search shows all matches directly inside the launcher, including older versions.
      section.blocks = undefined;
    }
    const existing = groups.get(key);
    if (existing) existing.sections.push(section);
    else groups.set(key, { key, engine, label, sections: [section] });
  }
  return [...groups.values()].map((group) => {
    if (group.engine === "agy") {
      group.sections.sort(
        (a, b) =>
          rank(a.provider!) - rank(b.provider!) ||
          (agyVariant(a.provider!)?.order ?? Number.MAX_SAFE_INTEGER) -
            (agyVariant(b.provider!)?.order ?? Number.MAX_SAFE_INTEGER),
      );
    }
    return group;
  });
}

/** At most three distinct saved setups, favorites first, then recent. The original rows retain their setup controls. */
export function quickPicks(input: Omit<SectionsInput, "view">): PanelRow[] {
  const saved = ["favorites", "recent"].flatMap((kind) =>
    panelSections({
      ...input,
      query: "",
      view: { kind: kind as "favorites" | "recent" },
    }).flatMap((s) => s.rows),
  );
  return saved
    .filter(
      (row, i) =>
        !saved.slice(0, i).some((before) => sameSetup(before.setup, row.setup)),
    )
    .slice(0, 3);
}

/** Search is one flat model list in provider order, with no family headings or recommended duplicates. */
export function launcherSearch(input: Omit<SectionsInput, "view">): PanelRow[] {
  return panelSections({
    ...input,
    promote: false,
    view: { kind: "all" },
    favorites: [],
    presets: [],
  }).flatMap((s) => s.rows);
}
