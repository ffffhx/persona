// Classic sidebar quota card collapse state (UsageBars.tsx only): kept out of first-screen `sidebar-usage.ts`
// so FIRST_SCREEN_BUDGET only pays for first-screen startup code.
import { useSyncExternalStore } from "react";

/** Whether the classic sidebar quota card is collapsed to its single-line header ("1") or expanded (default / absent). */
export const SIDEBAR_USAGE_COLLAPSED_KEY = "persona.sidebar-usage-collapsed";

let collapsedFallback = false;

function subscribe(l: () => void) {
  addEventListener("storage", l);
  return () => removeEventListener("storage", l);
}

export function sidebarUsageCollapsed(): boolean {
  try {
    const raw = localStorage.getItem(SIDEBAR_USAGE_COLLAPSED_KEY);
    if (raw === null) return false;
    return raw === "1" || raw === "true";
  } catch {
    return collapsedFallback;
  }
}

export function setSidebarUsageCollapsed(collapsed: boolean): void {
  collapsedFallback = collapsed;
  try {
    if (collapsed) localStorage.setItem(SIDEBAR_USAGE_COLLAPSED_KEY, "1");
    else localStorage.removeItem(SIDEBAR_USAGE_COLLAPSED_KEY);
  } catch {
    // storage unavailable: fall back to in-memory state for this session
  }
  dispatchEvent(new StorageEvent("storage", { key: SIDEBAR_USAGE_COLLAPSED_KEY }));
}

export function useSidebarUsageCollapsed(): boolean {
  return useSyncExternalStore(subscribe, sidebarUsageCollapsed, () => false);
}
