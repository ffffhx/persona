import type { SidebarPrefs } from "./sidebar-pages";
import { isProtectedNavPage } from "./sidebar-display";

export const isExtensionPage = (k: string) => k.startsWith("p:");

/** Built-in (non-extension) sidebar pages whose visibility follows `sidebar_enabled` (defaulting to legacy everyday pages). */
export const isBuiltInSidebarPage = (k: string) => !isExtensionPage(k);

// Freeze existing Core destinations independently of NAV_PAGES. A new catalog entry, top flag or
// order written by a reorder is not consent. Module and extension owners supply their own candidates.
const existingPages = new Set(["settings", "home", "health", "inbox", "messages", "starred", "workspace-board", "todos", "review-center", "tasks", "routines", "kb", "machines", "published"]);

export function sidebarPageEnabled({ k, modulePage }: { k: string; modulePage?: boolean }, prefs?: SidebarPrefs): boolean {
  // The hub also uses the extension slot for its reserved owners. Only existing Dashboards qualify there.
  if (isExtensionPage(k) && (!k.startsWith("p:-") || /^p:-pages\/(index|pg_[0-9a-f]{16})$/.test(k))) return true;
  if (existingPages.has(k) || modulePage) return true;
  return !!prefs && (prefs.shown.includes(k) || prefs.hidden.includes(k) || Object.hasOwn(prefs.assign ?? {}, k));
}

/** Whether a catalog page is visible in the sidebar / More list given `sidebar_enabled` and `sidebar_omitted`.
 *  Protected pages (`settings`) always stay visible; built-in pages follow `enabledBuiltIns` (when provided) and
 *  `omitted`; extension pages stay visible unless omitted. */
export function isSidebarPageVisible(
  k: string,
  enabledBuiltIns?: ReadonlySet<string>,
  omitted?: ReadonlySet<string>,
): boolean {
  if (isProtectedNavPage(k)) return true;
  if (omitted?.has(k)) return false;
  if (isBuiltInSidebarPage(k)) return enabledBuiltIns === undefined || enabledBuiltIns.has(k);
  return true;
}
