// The model panel of a Persona chat (#5033, docs/web/web.md "Model pill and model panel"), loaded on its pill's first tap
// (ModelPill.tsx AssistantModelPill): the shared panel (ui/model-panel, scope "assistant") fed with the assistant
// computer's providers (lib/assistant-panel.ts), a strip on top saying whether the chat follows the default or has its
// own pick, with the way back. On a hub that keeps picks a pick is PUT for the conversation (it holds from the next
// message, on every device), drawn at once and put back with the hub's words if it says no; following the default again
// is a DELETE. An older hub: the pick lasts for this page and goes with each message, as before. The new-conversation
// page: the pick goes with the conversation's start.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { BASE } from "../../lib/base";
import { api, errorText, sessionPath } from "../../lib/api";
import { assistantPickKey, assistantSetup, ASSISTANT_START_SERVICE_TIER_FEATURE, mainChatAgentMismatch, type AssistantChat, type AssistantSetup } from "../../lib/assistant-models";
import { assistantPanel, assistantPickOf } from "../../lib/assistant-panel";
import { pickEffort, pickFast, pickLauncher, pickModel } from "../../lib/assistant-chat";
import { conversationModelPath, dropConversationPick } from "../../lib/assistant-pick";
import { listedModel, modelSupportsFast } from "../../lib/launcher-models";
import { useChosenManager } from "../../lib/manager-choice";
import type { PanelConfig } from "../../lib/model-panel";
import { usePanelQuotas } from "../../lib/panel-quotas";
import { TYPED_MODELS_FEATURE } from "../../lib/model-id";
import { providerTitle } from "../../lib/provider-names";
import { effortTitle } from "../../lib/session-actions";
import { speedStep } from "../../lib/session-panel";
import { assistantLaunchers, forgetModel, modelList, readModels, useModelLists } from "../../lib/session-models";
import { getSession, hubHas, upsertSession, useStore } from "../../lib/store";
import type { ModelPick, Session } from "../../lib/types";
import { toast } from "../../ui/atoms";
import { ModelPanel } from "../../ui/model-panel/ModelPanel";
import { setServiceTier } from "./SessionDialogs";

/** PUT …/model {launcher, model?, effort?, machine_id}: kept for the conversation. Drawn at once; put back, with the hub's
 *  words (out of the computer's scope, gone, another engine than the chat runs, can't run assistant chats…), if it says
 *  no. */
async function keepPick(s: Session, pick: ModelPick): Promise<boolean> {
  const before = s.model_pick;
  upsertSession({ ...s, model_pick: pick });
  try {
    await api(conversationModelPath(s), { method: "PUT", json: { ...pick, machine_id: s.machine_id } });
    return true;
  } catch (e) {
    upsertSession({ ...(getSession(s.machine_id, s.session_id) ?? s), model_pick: before });
    toast(t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
    return false;
  }
}

/** POST …/modes {effort} on an older hub (what the effort chip did): drawn at once, put back if it fails. */
async function setEffort(s: Session, effort: string): Promise<boolean> {
  const before = s.effort;
  upsertSession({ ...s, effort });
  try {
    await api(`${sessionPath(s.machine_id, s.session_id)}/modes`, { method: "POST", json: { effort } });
    return true;
  } catch (e) {
    upsertSession({ ...(getSession(s.machine_id, s.session_id) ?? s), effort: before });
    toast(t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
    return false;
  }
}

/** The strip on top: where the setup comes from, the way back for a pick, and a concise hint for bound chats. */
export function PickStrip({
  chat,
  setup,
  named,
  mismatchConfigured,
  onBack,
}: {
  chat: AssistantChat;
  setup: AssistantSetup;
  named: string;
  mismatchConfigured?: string;
  onBack?: () => void;
}) {
  const text = !chat.session
    ? t("chat-modelpill.header_new", { setup: named })
    : setup.source === "pick"
      ? t(chat.kept ? "chat-modelpill.header_picked" : "chat-modelpill.header_picked_page", { setup: named })
      : setup.source === "default"
        ? t("chat-modelpill.header_default", { setup: named })
        : t("chat-modelpill.header_own", { setup: named });
  // When the system default has moved to another incompatible launcher/account, undoing a pick stays on this chat's
  // own bound launcher rather than following the new default.
  const back = chat.session && (!(chat.followsDefault ?? chat.isMain) || Boolean(mismatchConfigured))
    ? t("chat-modelpill.undo_pick")
    : t("chat-modelpill.follow_default");
  const hint = chat.session
    ? mismatchConfigured
      ? t("chat-modelpill.switch_launcher_mismatch", { configured: mismatchConfigured })
      : t("chat-modelpill.switch_launcher_hint")
    : undefined;
  return (
    <div className="border-b border-line px-3.5 py-2">
      <div data-pick-strip={setup.source} className="flex min-w-0 items-baseline gap-2 text-[12px] leading-[1.45] text-ink-2">
        <span className="min-w-0 flex-1 break-words">{text}</span>
        {setup.source === "pick" && onBack && (
          <button type="button" onClick={onBack} className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline">
            {back}
          </button>
        )}
      </div>
      {hint && (
        <p data-switch-launcher-hint={mismatchConfigured ? "mismatch" : "bound"} className="mt-1 text-[11px] leading-[1.4] text-ink-3">
          {hint}
        </p>
      )}
    </div>
  );
}

// Optional per-install labels for launchers whose catalogs do not report a funding source.
// Read when the picker opens. Older hubs serve their HTML shell for an absent static file.
function useLauncherFunding(mid: string) {
  const [saved, setSaved] = useState<{ mid: string; personal?: string[]; company?: string[] }>();
  useEffect(() => {
    if (!mid) return;
    const abort = new AbortController();
    fetch(`${BASE}/launcher-funding/${encodeURIComponent(mid)}.json`, { signal: abort.signal, cache: "no-cache" })
      .then(async response => {
        if (!response.ok || !response.headers.get("content-type")?.includes("application/json")) return;
        const data = await response.json();
        if (abort.signal.aborted || !data || typeof data !== "object") return;
        const names = (v: unknown) => Array.isArray(v) ? v.filter((name): name is string => typeof name === "string") : undefined;
        const personal = names(data.personal);
        const company = names(data.company);
        if (personal || company) setSaved({ mid, personal, company });
      })
      .catch(() => {});
    return () => abort.abort();
  }, [mid]);
  return saved?.mid === mid ? saved : undefined;
}

export function AssistantModelPanel({ chat, mid, anchor, onClose }: { chat: AssistantChat; mid: string; anchor: HTMLElement; onClose: () => void }) {
  const version = useModelLists();
  const funding = useLauncherFunding(mid);
  const typed = useStore((s) => hubHas(s.features, TYPED_MODELS_FEATURE));
  const chosen = useChosenManager();
  const startServiceTier = useStore((s) => hubHas(s.features, ASSISTANT_START_SERVICE_TIER_FEATURE)) && !chosen;
  const { info } = assistantLaunchers(mid);
  const setup = assistantSetup(chat, info);
  const engine = chat.session?.agent || "claude";
  // Any existing conversation is bound to its current launcher/account; only the empty new-chat page offers all launchers.
  const running = Boolean(chat.session);
  const defaultMismatch = mainChatAgentMismatch(chat, info, { ignorePick: true });
  const fast = Boolean(chat.session?.service_tiers?.some((x) => x.id === "priority"));
  const fastOn = Boolean(setup.fast);
  const { providers, state } = useMemo(
    () => assistantPanel(setup, info, (name) => modelList(mid, name, "assistant"), {
      personalLaunchers: funding?.personal,
      companyLaunchers: funding?.company,
      typed, engine, running, starting: !chat.session && startServiceTier, fast, fastOn,
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `version` stands for what was read
    [setup.provider, setup.model, setup.effort, setup.fast, info, mid, typed, engine, running, fast, fastOn, startServiceTier, version, funding],
  );
  const latest = () => (chat.session ? (getSession(chat.session.machine_id, chat.session.session_id) ?? chat.session) : undefined);
  const key = assistantPickKey(chat);

  // the page's own pick (an older hub, the new-conversation page): launcher, then its model, then the effort
  const keepHere = (pick: ModelPick) => {
    pickLauncher(key, pick.launcher);
    pickModel(key, pick.model);
    if (!chat.session) pickEffort(key, pick.effort);
  };
  const apply = async (pick: ModelPick): Promise<boolean> => {
    const s = latest();
    if (s && chat.kept) return keepPick(s, pick);
    keepHere(pick);
    // an older hub keeps the effort on the session (what the effort chip did)
    if (s && pick.effort && pick.effort !== s.effort) return setEffort(s, pick.effort);
    return true;
  };
  const onPick = async (config: PanelConfig) => {
    const list = modelList(mid, config.provider, "assistant").list;
    const pick = assistantPickOf(config, list, state.current);
    if (pick) {
      if (!(await apply(pick))) return false;
    } else if (config.provider !== state.current?.provider || config.model !== state.current.model) {
      return false;
    }
    if (!chat.session) {
      const row = list?.models.find((m) => m.id === config.model);
      const fast = Boolean(startServiceTier && config.fast && modelSupportsFast(row));
      if (!pick && fast) {
        // A Recent or Favorite can differ from the shown setup only by Fast. Pin every displayed start option anyway:
        // a cleared main must not revive its carried launcher, model or effort just because assistantPickOf saw no model edit.
        const pin = assistantPickOf(config, list, null);
        if (!pin) return false;
        keepHere(pin);
      }
      pickFast(fast);
    }
    return true;
  };
  const onApplyCurrent = async (patch: { effort?: string; fast?: boolean }) => {
    const s = latest();
    const now = state.current;
    if (!now || (patch.effort === undefined && patch.fast === undefined)) return false;
    let effortApplied = false;
    if (patch.fast !== undefined) {
      if (!s) {
        const list = modelList(mid, now.provider, "assistant").list;
        const row = list?.models.find((m) => m.id === now.model);
        if (patch.fast && (!startServiceTier || !modelSupportsFast(row))) return false;
        if (patch.fast) {
          // Pin every displayed start option: a cleared main must not revive its carried launcher, model or effort.
          const pick = assistantPickOf({ ...now, effort: patch.effort ?? now.effort }, list, null);
          if (!pick) return false;
          keepHere(pick);
          effortApplied = patch.effort !== undefined;
        }
        pickFast(patch.fast);
      } else {
        const speed = speedStep(s, patch.fast, true);
        if (!(speed && "service_tier" in speed && (await setServiceTier(s, speed.service_tier)))) return false;
      }
    }
    if (patch.effort === undefined || effortApplied) return true;
    const model = listedModel(providers.find(p => p.id === now.provider)?.models ?? [], now.model);
    const variantId = model?.effortIds?.[patch.effort];
    const pick = assistantPickOf({ ...now, model: variantId ?? now.model, effort: patch.effort }, modelList(mid, now.provider, "assistant").list, null);
    return pick ? apply(pick) : false;
  };
  const back = () => {
    const s = latest();
    if (s && chat.kept) void dropConversationPick(s);
    else {
      pickLauncher(key, undefined);
      pickEffort(key, undefined);
      pickFast(false);
    }
  };
  const onReload = (provider: string) => void readModels(mid, provider, { purpose: "assistant", again: true, first: provider === setup.provider });
  const onForget = (provider: string, model: string) => {
    void forgetModel(mid, provider, model, "assistant").then((error) => error && toast(error, "error"));
  };
  const launcher = info?.launchers.find((l) => l.name === setup.provider);
  const row = listedModel(providers.find((p) => p.id === setup.provider)?.models ?? [], state.current?.model ?? "");
  const named = [launcher ? providerTitle(launcher) : setup.provider, row?.name, row?.effortIds && effortTitle(state.current?.effort)].filter(Boolean).join(" · ");
  const mismatchLauncher = defaultMismatch
    ? info?.launchers.find((l) => l.name === defaultMismatch.configuredLauncher)
    : undefined;
  const mismatchConfigured = defaultMismatch
    ? (mismatchLauncher ? providerTitle(mismatchLauncher) : defaultMismatch.configuredLauncher)
    : undefined;

  const quotas = usePanelQuotas(mid, providers, info?.launchers);

  return (
    <ModelPanel
      anchor={anchor}
      onClose={onClose}
      providers={providers}
      state={state}
      scope="assistant"
      currentLauncher={setup.provider}
      quotas={quotas}
      onPick={onPick}
      onApplyCurrent={onApplyCurrent}
      onReload={onReload}
      onForget={onForget}
      header={<PickStrip chat={chat} setup={setup} named={named} mismatchConfigured={mismatchConfigured} onBack={back} />}
    />
  );
}
