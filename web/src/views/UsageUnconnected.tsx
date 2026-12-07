// Active model-switcher providers without subscription usage windows yet, loaded after mount by SidebarUsage so the
// cold first screen stays within FIRST_SCREEN_BUDGET (#10082, #10349).
import { useEffect, useState } from "react";
import { t as tr } from "../i18n";
import { assistantLaunchers, readAssistantLaunchers, useModelLists } from "../lib/session-models";
import { useStore } from "../lib/store";
import { liveAccounts, type UnconnectedProvider, type UsageAccount } from "../lib/usage-windows";

export interface CompanyQuotaEntry {
  id: string;
  note?: string;
  badge?: string;
}

export interface UsageProviderCandidate {
  name: string;
  display_name?: string;
  agent?: string;
  agent_type?: string;
  base_url?: string;
}

const BUILTIN_TITLES: Readonly<Record<string, string>> = {
  claude: "Claude Code",
  codex: "Codex",
  agy: "Antigravity",
};

function fundingBase(): string {
  const href = typeof document !== "undefined" ? document.querySelector("base")?.getAttribute("href") : null;
  if (!href) return "";
  try {
    return new URL(href, "http://x").pathname.replace(/\/+$/, "");
  } catch {
    return "";
  }
}

/** Providers offered in the model switcher that do not yet have a live subscription account in `live`. */
export function unconnectedUsageProviders(launchers: readonly UsageProviderCandidate[], live: readonly UsageAccount[]): UnconnectedProvider[] {
  const out: UnconnectedProvider[] = [];
  const seen = new Set<string>();
  for (const l of launchers) {
    if (!l.name || seen.has(l.name)) continue;
    seen.add(l.name);
    const title = l.display_name?.trim() || BUILTIN_TITLES[l.name] || l.name;
    const agent = (l.agent_type || l.agent || "claude").toLowerCase();
    const idLower = l.name.toLowerCase();
    const titleLower = title.toLowerCase();
    const matchedByProvider =
      !l.base_url &&
      ((agent === "codex" && live.some((a) => a.provider === "codex")) ||
        (agent === "claude" && live.some((a) => a.provider === "claude")) ||
        ((agent === "agy" || agent === "antigravity") && live.some((a) => a.provider === "agy" || a.provider === "antigravity")));
    const matchedByName = live.some(
      (a) =>
        a.name.toLowerCase() === titleLower ||
        a.name.toLowerCase() === idLower ||
        a.sources?.some((s) => s.toLowerCase() === titleLower || s.toLowerCase() === idLower),
    );
    if (matchedByProvider || matchedByName) continue;
    out.push({ id: l.name, title, agent });
  }
  return out;
}

export function UsageUnconnected({
  accounts,
  onChange,
  onCompany,
}: {
  accounts: UsageAccount[];
  onChange: (next: readonly UnconnectedProvider[]) => void;
  onCompany?: (next: readonly CompanyQuotaEntry[]) => void;
}) {
  const version = useModelLists();
  const mid = useStore((s) => s.assistant?.machine_id || s.machines.find((m) => m.online)?.id || s.machines[0]?.id || "");
  const [companyIds, setCompanyIds] = useState<ReadonlySet<string>>(() => new Set());
  useEffect(() => {
    if (mid) void readAssistantLaunchers(mid);
  }, [mid]);
  useEffect(() => {
    if (!mid || typeof fetch !== "function") {
      setCompanyIds(new Set());
      onCompany?.([]);
      return;
    }
    const abort = new AbortController();
    fetch(`${fundingBase()}/launcher-funding/${encodeURIComponent(mid)}.json`, { signal: abort.signal, cache: "no-cache" })
      .then(async (response) => {
        if (!response.ok || !response.headers.get("content-type")?.includes("application/json")) return;
        const data = await response.json();
        if (abort.signal.aborted || !data || typeof data !== "object" || !Array.isArray(data.company)) return;
        const notes = data.company_notes && typeof data.company_notes === "object" ? (data.company_notes as Record<string, unknown>) : {};
        const badge = tr("chat-modelpanel.quota_company");
        const entries: CompanyQuotaEntry[] = data.company
          .filter((id: unknown): id is string => typeof id === "string" && id.trim() !== "")
          .map((id: string) => ({ id, note: typeof notes[id] === "string" ? notes[id] : undefined, badge }));
        setCompanyIds(new Set(entries.map((e) => e.id.toLowerCase())));
        onCompany?.(entries);
      })
      .catch(() => {});
    return () => abort.abort();
  }, [mid, onCompany]);
  const launchers = mid ? assistantLaunchers(mid).info?.launchers : undefined;
  useEffect(() => {
    const raw = launchers ? unconnectedUsageProviders(launchers, liveAccounts(accounts)) : [];
    onChange(companyIds.size ? raw.filter((p) => !companyIds.has(p.id.toLowerCase())) : raw);
  }, [launchers, accounts, version, companyIds, onChange]);
  return null;
}

export { UsageRefresh } from "./UsageRefresh";
