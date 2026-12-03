// What a Persona chat's model pill says (#5033, docs/web/web.md "Model pill and model panel"; docs/assistant/model-config.md
// "A conversation's own model"): the launcher, model and effort its next message runs on, and where that comes from.
// A Persona chat switches models freely: its own pick is kept on the hub (`model_pick`, feature `assistant_model_pick`)
// and holds from the next message on every device, for every Persona chat (#9248); without one the main chat, a leader
// and the background supervisor follow Model configuration › Main chat and another chat keeps what it started with. On an older hub a pick lasts for this page and goes with each message
// (lib/assistant-chat.ts), as before; the new-conversation page's pick goes with the conversation's start. First-screen
// code: the panel's own data is lib/assistant-panel.ts, loaded with the panel.
import { agentId, sessionAgent } from "./agent-kind";
import { explicitLauncherModel } from "./compatibility";
import { conversationKey, launcherOffered, NEW_CONVERSATION, pickedEffort, pickedFast, pickedLauncher, pickedModel } from "./assistant-chat";
import { modelName, modelSupportsFast, type LauncherDefault } from "./launcher-models";
import { providerTitle } from "./provider-names";
import { currentModelRow, modelLabel, type AssistantLaunchers, type ModelList, type PillView } from "./session-models";
import type { ModelPick, Session } from "./types";

/** The hub keeps a Persona chat's pick (`model_pick`, PUT / DELETE …/conversations/{id}/model). */
export const ASSISTANT_MODEL_PICK_FEATURE = "assistant_model_pick";

/** The hub accepts a native service tier with a conversation's first message. */
export const ASSISTANT_START_SERVICE_TIER_FEATURE = "assistant_start_service_tier";

/** A Persona chat as its pill sees it. */
export interface AssistantChat {
  /** Absent: the new-conversation page. */
  session?: Session;
  isMain: boolean;
  /** Without a pick, the next message runs on Model configuration › Main chat rather than on what the conversation ran
   *  before: the main conversation, a leader and the background supervisor (hub: sendModel). Absent: the main one only. */
  followsDefault?: boolean;
  /** The default it follows when that is not Main chat's: the background supervisor's own model purpose (`assistant.supervise`,
   *  which follows Main chat until it is set apart). Absent: the one `?purpose=assistant` gave. */
  def?: LauncherDefault | null;
  /** The hub keeps picks (ASSISTANT_MODEL_PICK_FEATURE). */
  kept: boolean;
  /** The assistant's own launcher (AssistantInfo.launcher), for when nothing else says. */
  config?: string;
}

/** Where a chat's setup comes from: its own pick; the default (the main chat, the new-conversation page); or what it
 *  started with (another chat). */
export type SetupSource = "pick" | "default" | "own";

/** What the chat's next message runs on: model absent is the launcher's default entry, effort absent the default's. */
export interface AssistantSetup {
  provider: string;
  model?: string;
  effort?: string;
  /** Fast selected for this start, or acknowledged on the running native thread. */
  fast?: boolean;
  source: SetupSource;
}

/** The key of this page's picks for the chat (an older hub's, the new-conversation page's). */
export const assistantPickKey = (c: Pick<AssistantChat, "session">) => (c.session ? conversationKey(c.session.machine_id, c.session.session_id) : NEW_CONVERSATION);

/** The chat's own pick: `model_pick` on a hub that keeps it, else this page's (an older hub, the new-conversation page). */
export function assistantPick(c: AssistantChat): ModelPick | undefined {
  if (c.session && c.kept) return c.session.model_pick?.launcher ? c.session.model_pick : undefined;
  const key = assistantPickKey(c);
  const launcher = pickedLauncher(key);
  if (!launcher) return undefined;
  const out: ModelPick = { launcher };
  const model = pickedModel(key);
  const effort = pickedEffort(key);
  if (model) out.model = model;
  if (effort) out.effort = effort;
  return out;
}

export interface MainChatAgentMismatch {
  configuredLauncher: string;
  configuredAgent: string;
  actualLauncher: string;
  actualAgent: string;
}

// Model configuration prefixes launcher providers; a session names the same launcher without that prefix.
const canonicalLauncher = (name: string) => name.startsWith("launcher.") ? name.slice("launcher.".length) : name;

/** The built-in Antigravity account profile a launcher name maps to ("agy-pro" or "agy-ultra"), or undefined for others. */
export function agyLauncherProfile(name: string | undefined | null): "agy-pro" | "agy-ultra" | undefined {
  const canonical = canonicalLauncher((name ?? "").trim());
  if (canonical === "agy-ultra") return "agy-ultra";
  if (canonical === "agy-pro" || canonical === "agy") return "agy-pro";
  return undefined;
}

/** The Antigravity account profile an existing session is permanently bound to (session_id prefix and execution metadata
 *  take precedence over the mutable launcher field). */
export function sessionAgyProfile(s: Pick<Session, "session_id" | "launcher" | "agy_execution">): "agy-pro" | "agy-ultra" | undefined {
  if (s.session_id.startsWith("agy-ultra-")) return "agy-ultra";
  if (s.session_id.startsWith("agy-pro-")) return "agy-pro";
  if (s.agy_execution?.profile === "ultra") return "agy-ultra";
  if (s.agy_execution?.profile === "pro") return "agy-pro";
  return agyLauncherProfile(s.launcher);
}

/** The launcher an existing session is bound to: for AGY profile sessions, resolves to the matching profile launcher
 *  even if `session.launcher` is missing or stale; for others, `session.launcher`. */
export function sessionBoundLauncher(s: Pick<Session, "session_id" | "launcher" | "agy_execution">, info?: AssistantLaunchers): string | undefined {
  const profile = sessionAgyProfile(s);
  if (profile) {
    if (s.launcher && agyLauncherProfile(s.launcher) === profile) {
      if (info?.launchers.some((l) => l.name === s.launcher)) return s.launcher;
      if (info?.launchers.some((l) => l.name === profile)) return profile;
      return s.launcher;
    }
    return profile;
  }
  return s.launcher || undefined;
}

/** A confirmed default-setting mismatch: both launchers' binding kinds are known and differ (different engine, or
 *  different Antigravity account profile such as agy-pro vs agy-ultra). An unloaded list, an unknown default, another
 *  launcher of the same binding kind, or (unless `ignorePick` is set) a conversation's own pick changes nothing. */
export function mainChatAgentMismatch(
  c: AssistantChat,
  info: AssistantLaunchers | undefined,
  options?: { ignorePick?: boolean },
): MainChatAgentMismatch | undefined {
  const s = c.session;
  if (!s || !(c.followsDefault ?? c.isMain) || !info || (!options?.ignorePick && assistantPick(c))) return undefined;
  const actualLauncher = sessionBoundLauncher(s, info);
  if (!actualLauncher) return undefined;
  const def = c.def === undefined ? info.def : c.def;
  const configuredLauncher = def?.provider || c.config;
  if (!configuredLauncher || canonicalLauncher(configuredLauncher) === canonicalLauncher(actualLauncher)) return undefined;
  const configured = info.launchers.find((l) => l.name === configuredLauncher)
    ?? info.launchers.find((l) => canonicalLauncher(l.name) === canonicalLauncher(configuredLauncher));
  const configuredProfile = agyLauncherProfile(configured?.name ?? configuredLauncher);
  if (!configured && !configuredProfile) return undefined;
  const configuredAgent = configuredProfile ?? agentId(configured!.agent_type || configured!.agent);
  const actualAgent = sessionAgyProfile(s) ?? agentId(sessionAgent(s).agent);
  if (configuredAgent === actualAgent) return undefined;
  return { configuredLauncher, configuredAgent, actualLauncher, actualAgent };
}

/** The setup the chat's next message runs on (as the hub decides it, assistant/start.go sendModel). */
export function assistantSetup(c: AssistantChat, info: AssistantLaunchers | undefined): AssistantSetup {
  const s = c.session;
  const pick = assistantPick(c);
  const fast = s?.service_tier === "priority" || (!s && pickedFast());
  if (pick) return { provider: pick.launcher, model: pick.model, effort: pick.effort ?? s?.effort, ...(fast ? { fast: true } : {}), source: "pick" };
  const mismatch = mainChatAgentMismatch(c, info);
  if (s && mismatch) return { provider: mismatch.actualLauncher, model: s.model, effort: s.effort, ...(fast ? { fast: true } : {}), source: "own" };
  const def = c.def === undefined ? info?.def : c.def;
  const bound = s ? sessionBoundLauncher(s, info) : undefined;
  if (!s || (c.followsDefault ?? c.isMain)) {
    const provider = def?.provider || c.config || bound || "claude";
    return { provider, model: def?.model || (bound === provider ? s?.model : undefined), effort: s?.effort ?? (def?.effort || undefined), ...(fast ? { fast: true } : {}), source: "default" };
  }
  // a launcher the list no longer offers is not what the next message runs on: the hub moves the chat to the assistant's,
  // except an AGY profile session whose session_id stays bound to its profile.
  const own = bound && launcherOffered(info?.launchers ?? null, bound) ? bound : undefined;
  if (!own && sessionAgyProfile(s) && bound) {
    return { provider: bound, model: s.model, effort: s.effort, ...(fast ? { fast: true } : {}), source: "own" };
  }
  return { provider: own || c.config || "claude", model: own ? s.model : undefined, effort: s.effort, ...(fast ? { fast: true } : {}), source: "own" };
}

/** What the pill draws: the launcher (its name for people), the model as its list names it (none set: its default entry,
 *  else the model it is configured with), the effort, Fast. */
export function assistantPillView(c: AssistantChat, setup: AssistantSetup, info: AssistantLaunchers | undefined, e: ModelList): PillView {
  const launcher = info?.launchers.find((l) => l.name === setup.provider)
    ?? info?.launchers.find((l) => canonicalLauncher(l.name) === canonicalLauncher(setup.provider));
  const row = currentModelRow(e.list?.models ?? [], setup.model);
  const id = setup.model || explicitLauncherModel(launcher?.model);
  const out: PillView = {
    engine: agentId(launcher?.agent_type || launcher?.agent || c.session?.agent),
    provider: launcher ? providerTitle(launcher) : setup.provider,
    loading: e.list === undefined && Boolean(e.loading),
    failed: e.list === undefined && Boolean(e.error),
  };
  const model = row ? modelName(row, id) : id ? modelLabel(id) : undefined;
  if (model) out.model = model;
  // Native AGY labels already include the selected effort.
  if (setup.effort && !(out.engine === "agy" && /\((?:minimal|low|medium|high|xhigh|max|ultra)\)$/i.test(model ?? ""))) out.effort = setup.effort;
  if (setup.fast && (c.session || modelSupportsFast(row))) out.fast = true;
  return out;
}
