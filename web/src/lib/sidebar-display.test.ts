// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  DEFAULT_ENABLED_BUILT_IN_PAGES,
  DEFAULT_ROW_DISPLAY,
  ENABLED_NAV_PAGES_KEY,
  getHiddenNavPages,
  getLocalEnabledNavPages,
  getSidebarRowDisplay,
  HIDDEN_NAV_PAGES_KEY,
  isDefaultRowDisplay,
  isNavPageHidden,
  isProtectedNavPage,
  parseEnabledNavPages,
  parseHiddenNavPages,
  parseRowDisplay,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
  resetSidebarRowDisplay,
  restoreHiddenNavPages,
  restoreLocalEnabledNavPages,
  restoreSidebarRowDisplay,
  ROW_DISPLAY_KEY,
  setLocalEnabledNavPage,
  setNavPageHidden,
  setSidebarRowDisplayOption,
  toggleNavPageHidden,
  toggleSidebarRowDisplayOption,
} from "./sidebar-display";

beforeEach(() => {
  localStorage.clear();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
});

afterEach(() => {
  localStorage.clear();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
});

describe("sidebar row display preferences", () => {
  it("starts with the direction badge, origin mark and machine badge hidden without writing to localStorage", () => {
    expect(getSidebarRowDisplay()).toEqual(DEFAULT_ROW_DISPLAY);
    expect(getSidebarRowDisplay()).toMatchObject({ directionBadge: false, originMark: false, machineBadge: false });
    expect(isDefaultRowDisplay(getSidebarRowDisplay())).toBe(true);
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeNull();
  });

  it("toggles each metadata option independently and cleans storage when back at defaults", () => {
    toggleSidebarRowDisplayOption("machineBadge");
    expect(getSidebarRowDisplay()).toEqual({
      todoTag: true,
      directionBadge: false,
      machineBadge: true,
      originMark: false,
      timestamp: true,
      secondaryHints: true,
    });
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBe('{"machineBadge":true}');

    toggleSidebarRowDisplayOption("directionBadge");
    expect(getSidebarRowDisplay().directionBadge).toBe(true);
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBe('{"directionBadge":true,"machineBadge":true}');

    setSidebarRowDisplayOption("originMark", true);
    setSidebarRowDisplayOption("timestamp", false);
    setSidebarRowDisplayOption("secondaryHints", false);
    expect(getSidebarRowDisplay()).toEqual({
      todoTag: true,
      directionBadge: true,
      machineBadge: true,
      originMark: true,
      timestamp: false,
      secondaryHints: false,
    });

    const before = resetSidebarRowDisplay();
    expect(before).toEqual({
      todoTag: true,
      directionBadge: true,
      machineBadge: true,
      originMark: true,
      timestamp: false,
      secondaryHints: false,
    });
    expect(getSidebarRowDisplay()).toEqual(DEFAULT_ROW_DISPLAY);
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeNull();

    restoreSidebarRowDisplay(before);
    expect(getSidebarRowDisplay()).toEqual(before);
  });

  it("recovers safely from corrupted storage values and syncs across tabs", () => {
    expect(parseRowDisplay("not-json")).toEqual(DEFAULT_ROW_DISPLAY);
    expect(parseRowDisplay("null")).toEqual(DEFAULT_ROW_DISPLAY);
    expect(parseRowDisplay('{"machineBadge":"nope","directionBadge":"nope","originMark":true}')).toEqual({
      todoTag: true,
      directionBadge: false,
      machineBadge: false,
      originMark: true,
      timestamp: true,
      secondaryHints: true,
    });
    expect(parseRowDisplay('{"directionBadge":true}').directionBadge).toBe(true);

    localStorage.setItem(ROW_DISPLAY_KEY, '{"timestamp":false}');
    window.dispatchEvent(new StorageEvent("storage", { key: ROW_DISPLAY_KEY }));
    expect(getSidebarRowDisplay().timestamp).toBe(false);
    expect(getSidebarRowDisplay().directionBadge).toBe(false);
    expect(getSidebarRowDisplay().machineBadge).toBe(false);

    localStorage.clear();
    window.dispatchEvent(new StorageEvent("storage", { key: null }));
    expect(getSidebarRowDisplay()).toEqual(DEFAULT_ROW_DISPLAY);
  });
});

describe("sidebar hidden navigation page preferences", () => {
  it("hides and restores optional built-in and extension pages including the sidebar settings row", () => {
    expect(getHiddenNavPages().size).toBe(0);
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBeNull();

    toggleNavPageHidden("review-center");
    toggleNavPageHidden("p:demo/panel");
    expect(isNavPageHidden("review-center")).toBe(true);
    expect(isNavPageHidden("p:demo/panel")).toBe(true);
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBe('["p:demo/panel","review-center"]');

    // Settings sidebar row stays protected from being hidden
    expect(isProtectedNavPage("settings")).toBe(true);
    setNavPageHidden("settings", true);
    expect(isNavPageHidden("settings")).toBe(false);
    expect(parseHiddenNavPages('["settings","review-center"]').has("settings")).toBe(false);
    expect(parseHiddenNavPages('["settings","review-center"]').has("review-center")).toBe(true);
    toggleNavPageHidden("settings");
    expect(isNavPageHidden("settings")).toBe(false);

    const before = resetHiddenNavPages();
    expect(before.sort()).toEqual(["p:demo/panel", "review-center"]);
    expect(getHiddenNavPages().size).toBe(0);
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBeNull();

    restoreHiddenNavPages([...before, "settings"]);
    expect([...getHiddenNavPages()].sort()).toEqual(["p:demo/panel", "review-center"]);
  });

  it("defaults local enabled built-in pages to legacy everyday pages, allows explicit disable, and syncs across tabs", () => {
    expect(getLocalEnabledNavPages()).toEqual(DEFAULT_ENABLED_BUILT_IN_PAGES);
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toBeNull();

    // Disabling a non-protected built-in page persists the modified list; disabling protected settings is ignored.
    setLocalEnabledNavPage("home", false);
    setLocalEnabledNavPage("settings", false);
    expect(getLocalEnabledNavPages().has("home")).toBe(false);
    expect(getLocalEnabledNavPages().has("settings")).toBe(true);
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).not.toBeNull();
    expect(parseEnabledNavPages('["home","inbox"]').has("settings")).toBe(true);

    const before = resetLocalEnabledNavPages();
    expect(before).not.toContain("home");
    expect(before).toContain("settings");
    expect(getLocalEnabledNavPages()).toEqual(DEFAULT_ENABLED_BUILT_IN_PAGES);
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toBeNull();

    restoreLocalEnabledNavPages(before);
    expect(getLocalEnabledNavPages().has("home")).toBe(false);

    localStorage.setItem(ENABLED_NAV_PAGES_KEY, '["inbox"]');
    window.dispatchEvent(new StorageEvent("storage", { key: ENABLED_NAV_PAGES_KEY }));
    expect([...getLocalEnabledNavPages()].sort()).toEqual(["inbox", "settings"]);
  });

  it("syncs hidden navigation pages across tabs via storage events", () => {
    localStorage.setItem(HIDDEN_NAV_PAGES_KEY, '["kb","p:ext/tool"]');
    window.dispatchEvent(new StorageEvent("storage", { key: HIDDEN_NAV_PAGES_KEY }));
    expect(isNavPageHidden("kb")).toBe(true);
    expect(isNavPageHidden("p:ext/tool")).toBe(true);

    localStorage.removeItem(HIDDEN_NAV_PAGES_KEY);
    window.dispatchEvent(new StorageEvent("storage", { key: HIDDEN_NAV_PAGES_KEY }));
    expect(getHiddenNavPages().size).toBe(0);
  });
});
