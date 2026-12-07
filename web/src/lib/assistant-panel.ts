// The model panel's data for a Persona chat (#5033, docs/web/web.md "Model pill and model panel"; docs/assistant/
// model-config.md "A conversation's own model"), and what a pick sends. The providers are what the assistant's computer
// lists for the main chat (`?purpose=assistant`): its rc-file aliases and PATH wrappers, plain claude and the Model
// providers that can run it (launchers and Messages-protocol direct APIs), each with its model list; then what can't run
// it there (Responses / Chat Completions direct APIs, providers out of the computer's scope or with their own sign-in…),
// listed off with the hub's reason rather than hidden. A chat that already runs keeps its engine (Claude Code can't
// resume a Codex thread, nor Codex a Claude transcript), so a provider of another engine is off there too, as in an
// Agent's panel; the new-conversation page runs nothing yet and offers every kind. Every pickable provider switches the
// same way, from the next message, so "Recommended" is the provider the chat runs on now and the others keep their own
// groups. Loaded with the panel, not with the composer.
import { CODEX_EFFORTS } from "./session-actions";
import { t } from "../i18n";
import { agentId, providerAgent } from "./agent-kind";
import { explicitLauncherModel } from "./compatibility";
import type { AssistantSetup } from "./assistant-models";
import { ALL_EFFORTS, defaultModel, modelName, modelSupportsFast, typedModelOffered, type AgentModel, type LauncherModels } from "./launcher-models";
import { validModelId } from "./model-id";
import { cleanSetup, type PanelConfig, type PanelModel, type PanelProvider, type PanelState } from "./model-panel";
import { providerTitle } from "./provider-names";
import { currentModelRow, modelLabel, type AssistantLaunchers, type ModelList } from "./session-models";
import type { ModelPick } from "./types";

/** A model of a launcher's list as the panel shows it: an ID typed before takes any of Claude Code's efforts (nobody
 *  knows which it has). */
function panelModel(m: AgentModel, engine: string, catalogFast: boolean, defaultFallback?: string): PanelModel {
  const fallback = m.default || m.id === "default" ? defaultFallback : undefined;
  const out: PanelModel = { id: m.id, name: modelName(m, fallback), efforts: m.efforts ?? (m.custom && engine === "claude" ? ALL_EFFORTS : []) };
  if (m.description) out.description = m.description;
  const resolved = m.resolved || fallback;
  if (resolved) out.resolved = resolved;
  if (m.aliases?.length) out.aliases = m.aliases;
  if (m.default_effort) out.defaultEffort = m.default_effort;
  if (catalogFast && modelSupportsFast(m)) out.fast = true;
  if (m.custom) out.custom = true;
  return out;
}

// AGY lists each reasoning level as a selectable model ID. Require both the ID and the
// display name to identify that level, so distinct models such as Orchestrator (Neon) stay separate.
function agyEffortVariant(model: { id: string; name: string; custom?: boolean }) {
  const match = /^(.+) \((minimal|low|medium|high|xhigh|max|ultra)\)$/i.exec(model.name);
  const effort = match?.[2].toLowerCase();
  if (!match || !effort || model.custom || !model.id.endsWith(`-${effort}`)) return;
  return { base: model.id.slice(0, -effort.length - 1), name: match[1], effort };
}

function groupAgyEfforts(models: PanelModel[], preferred?: string): PanelModel[] {
  const groups = new Map<string, PanelModel[]>();
  for (const model of models) {
    const variant = agyEffortVariant(model);
    if (!variant) continue;
    const key = variant.base + "\n" + variant.name;
    const group = groups.get(key) ?? [];
    group.push(model);
    groups.set(key, group);
  }
  const merged = new Map<PanelModel, PanelModel>();
  const hidden = new Set<PanelModel>();
  for (const members of groups.values()) {
    if (members.length < 2) continue;
    const [first, ...others] = members;
    const { name, base } = agyEffortVariant(first)!;
    const variants = members.map(m => [agyEffortVariant(m)!.effort, m.id] as const);
    const effortIds = Object.fromEntries(variants);
    const preferredId = members.find(m => m.id === preferred || m.name === preferred)?.id ?? first.id;
    merged.set(first, {
      ...first, name, effortIds, efforts: CODEX_EFFORTS.map(level => level.id).filter(level => effortIds[level]),
      defaultEffort: preferredId.slice(base.length + 1),
      aliases: members.flatMap(m => [m.id, ...(m.aliases ?? [])]),
    });
    for (const other of others) hidden.add(other);
  }
  return models.filter(m => !hidden.has(m)).map(m => merged.get(m) ?? m);
}

export interface AssistantPanel {
  providers: PanelProvider[];
  state: PanelState;
}

export interface AssistantPanelOptions {
  /** Personally funded launchers declared by the owner of this computer, for catalogs without a reported source. */
  personalLaunchers?: readonly string[];
  /** Company-funded launchers declared by the owner of this computer, for catalogs without a reported source. */
  companyLaunchers?: readonly string[];
  /** The hub takes a model ID typed by hand for a Persona chat (`typed_models`). */
  typed?: boolean;
  /** The engine the chat runs, for a launcher the list doesn't have. */
  engine?: string;
  /** The chat already has a bound session: show only its current launcher and that launcher's selectable models,
   *  omitting other launchers/accounts and unavailable providers. Not set on the new-conversation page. */
  running?: boolean;
  /** A new conversation may choose an advertised native speed for its first turn. */
  starting?: boolean;
  /** The chat has Codex's Fast speed: the model it runs offers it ("as it runs": on when `fastOn`). */
  fast?: boolean;
  fastOn?: boolean;
}

const canonicalLauncher = (name: string) => name.startsWith("launcher.") ? name.slice("launcher.".length) : name;

/** The panel's providers and state for a Persona chat running `setup`: `info` the computer's launchers for the main chat
 *  (undefined before they are read), `listOf` each launcher's list as read. */
export function assistantPanel(setup: AssistantSetup, info: AssistantLaunchers | undefined, listOf: (launcher: string) => ModelList, o: AssistantPanelOptions = {}): AssistantPanel {
  const { typed = false, engine = "claude", running = false } = o;
  const allLaunchers = info?.launchers ?? [];
  const exactBound = running ? allLaunchers.find((l) => l.name === setup.provider) : undefined;
  const canonicalBound = running && !exactBound
    ? allLaunchers.find((l) => canonicalLauncher(l.name) === canonicalLauncher(setup.provider))
    : undefined;
  const launchers = running ? (exactBound ? [exactBound] : canonicalBound ? [canonicalBound] : []) : allLaunchers;
  const providers: PanelProvider[] = launchers.map((l) => {
    const kind = agentId(providerAgent(l.agent_type || l.agent || "claude", l.name));
    const e = listOf(l.name);
    const isDefault = info?.def?.provider === l.name;
    const configuredModel = explicitLauncherModel(l.model);
    const configured = (isDefault && info?.def?.model) || configuredModel;
    const defaultRow = currentModelRow(e.list?.models ?? [], configured) ?? defaultModel(e.list?.models ?? []);
    const defaultName = defaultRow ? (defaultRow.resolved ? modelLabel(defaultRow.resolved) : modelName(defaultRow)) : configured ? modelLabel(configured) : undefined;
    const p: PanelProvider = { id: l.name, name: providerTitle(l), engine: kind, models: null, isDefault, defaultModel: defaultName };
    if (e.list === undefined) {
      if (e.error) p.error = e.error;
      else p.loading = true;
    } else {
      let models = (e.list?.models ?? []).map((m) => panelModel(m, kind, Boolean(o.starting), configured));
      // a launcher that fixes its own --model takes no model with a pick: what it runs by default, only
      if (e.list?.locked) models = models.filter((m) => m.id === defaultModel(e.list?.models ?? [])?.id);
      // no list to read (a direct API the computer can't ask, an older hub): the model it is configured with
      if (!models.length && configured) models = [{ id: configured, name: modelLabel(configured), efforts: kind === "claude" ? ALL_EFFORTS : [] }];
      p.models = models;
    }
    if (typed && typedModelOffered(kind, e.list)) p.typable = true;
    return p;
  });
  const activeProvider = (exactBound ?? canonicalBound)?.name ?? setup.provider;
  // what the chat runs on, when the list doesn't have it (yet): plain claude is always there; another one is gone
  if (info && !providers.some((p) => p.id === activeProvider)) {
    const claude = activeProvider === "claude";
    const e = listOf(activeProvider);
    const models = e.list ? e.list.models.map((m) => panelModel(m, engine, Boolean(o.starting))) : setup.model ? [{ id: setup.model, name: modelLabel(setup.model), efforts: [] }] : [];
    providers.unshift({ id: activeProvider, name: activeProvider, engine, models: claude && !e.list ? null : models, ...(claude ? (e.list ? {} : { loading: true }) : { unavailable: t("chat-modelpill.provider_gone") }) });
  }
  // what can't run it, a Paseo provider among them: that provider is its engine, never "paseo" (#8142).
  // Shown only on the new-conversation page; an existing bound chat keeps only its own launcher's selectable models.
  if (!running) {
    for (const u of info?.unavailable ?? []) {
      if (providers.some((p) => p.id === u.name)) continue;
      providers.push({ id: u.name, name: providerTitle(u), engine: agentId(providerAgent(u.agent || "claude", u.name)), models: null, unavailable: u.reason });
    }
  }

  for (const provider of providers) {
    const catalog = listOf(provider.id).list;
    if (provider.engine === "agy" && provider.models) {
      provider.models = groupAgyEfforts(provider.models, provider.defaultModel ?? defaultModel(catalog?.models ?? [])?.id);
    }
    const source = catalog?.quota_source
      ?? (o.companyLaunchers?.includes(provider.id) ? "company"
        : o.personalLaunchers?.includes(provider.id) ? "personal"
        : undefined);
    provider.quotaSourceLabel = source === "company_first" ? t("chat-modelpanel.quota_company_first")
      : source === "company" ? t("chat-modelpanel.quota_company")
      : source === "personal" ? t("chat-modelpanel.quota_personal")
      : t("chat-modelpanel.quota_unknown");
  }

  const own = providers.find((p) => p.id === activeProvider);
  const catalog = listOf(activeProvider).list?.models ?? [];
  const row = currentModelRow(catalog, setup.model) ?? (own?.engine === "agy" ? catalog.find(m => m.name === setup.model) : undefined);
  const model = row?.id ?? setup.model ?? explicitLauncherModel(launchers.find((l) => l.name === activeProvider)?.model);
  if (o.fast && model && own?.models) own.models = own.models.map((m) => (m.id === model ? { ...m, fast: true } : m));
  const currentRow = own?.models?.find((m) => m.id === model);
  const canFast = Boolean(currentRow?.fast || o.fast);
  const state: PanelState = {
    current: model ? cleanSetup({ provider: activeProvider, model, effort: (own?.engine === "agy" && row ? agyEffortVariant(row)?.effort : undefined) ?? setup.effort, fast: canFast && Boolean(setup.fast || o.fastOn) }) : null,
    recommended: own && !own.unavailable ? [activeProvider] : [],
  };
  return { providers, state };
}

/** What a pick of `config` keeps for the chat: the launcher, the model unless it is the launcher's default entry, the
 *  effort when the setup has one. null: nothing to keep (an ID the hub would refuse, or the setup the chat runs now). */
export function assistantPickOf(config: PanelConfig, list: LauncherModels | null | undefined, current: PanelConfig | null): ModelPick | null {
  const row = list?.models.find((m) => m.id === config.model);
  if (!row && !validModelId(config.model)) return null;
  if (current && current.provider === config.provider && current.model === config.model && (current.effort || "") === (config.effort || "")) return null;
  const pick: ModelPick = { launcher: config.provider };
  // A native variant ID selects the effort even on runtimes without an independent thought_level for it.
  if (list?.agent === "agy" && !list.locked && row && agyEffortVariant(row)) {
    pick.model = row.id;
    if (config.effort && row.efforts?.includes(config.effort)) pick.effort = config.effort;
    return pick;
  }
  if (!row?.default) pick.model = config.model;
  if (config.effort) pick.effort = config.effort;
  return pick;
}
