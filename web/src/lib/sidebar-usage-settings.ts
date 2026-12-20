// Settings › General › Basics & navigation's writes of the sidebar usage card's choices (lib/sidebar-usage.ts). Only Settings
// writes them, so this stays off the first screen (FIRST_SCREEN_BUDGET); the views that read the choices hear of a
// change through the storage event this sends, as they hear of another tab's.
import { SIDEBAR_USAGE_ALERT_KEY, SIDEBAR_USAGE_KEY, USAGE_ALERT_DEFAULT, USAGE_ALERT_MAX, USAGE_ALERT_MIN, type SidebarUsageMode } from "./sidebar-usage";

export const SIDEBAR_USAGE_MODES: readonly SidebarUsageMode[] = ["off", "attention", "always"];
export const USAGE_ALERT_STEP = 5;

function write(key: string, value: string | null) {
  try {
    if (value === null) localStorage.removeItem(key);
    else localStorage.setItem(key, value);
  } catch {
    // storage unavailable: nothing is kept, the default stays
  }
  dispatchEvent(new StorageEvent("storage", { key }));
}

export function setSidebarUsageMode(mode: SidebarUsageMode): void {
  write(SIDEBAR_USAGE_KEY, mode === "off" ? "0" : mode === "attention" ? "attention" : "always");
}

/** Stores a level from the slider (rounded, kept in range); the default stores nothing. */
export function setUsageAlertAt(percent: number): void {
  const n = Math.min(USAGE_ALERT_MAX, Math.max(USAGE_ALERT_MIN, Math.round(percent)));
  write(SIDEBAR_USAGE_ALERT_KEY, n === USAGE_ALERT_DEFAULT ? null : String(n));
}
