// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DEFAULT_OMITTED_NAV_PAGES, withDefaultOmittedNavPages } from "../lib/sidebar-display";
import { resetSidebarPrefs, setPageShown } from "../lib/sidebar-pages";
import type { UIPlace } from "../lib/extension-ui-slots";

const state = vi.hoisted(() => ({
  extensionPages: [] as UIPlace[],
  boardEnabled: true as boolean | null,
  moduleNavs: [] as Array<{ key: string; path: string; icon: "users"; label: () => string; after: string }>,
}));

vi.mock("../lib/extension-slots", async (original) => {
  const real = await original<typeof import("../lib/extension-slots")>();
  return {
    ...real,
    useExtensionSlot: (slot: string) => (slot === "nav_page" ? state.extensionPages : []),
    useExtensionPlaceLookup: () => () => undefined,
  };
});
vi.mock("../lib/workspace-board-read", () => ({
  useWorkspaceBoardSetting: () => ({ enabled: state.boardEnabled }),
}));
vi.mock("../core/module-host", async (original) => {
  const real = await original<typeof import("../core/module-host")>();
  return {
    ...real,
    enabledNavItems: () => state.moduleNavs,
    moduleOn: (id: string) => id === "external-review",
    useModuleStates: () => ({}),
  };
});

import { useNavPages } from "./SidebarParts";

const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });

let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;

beforeEach(() => {
  localStorage.clear();
  resetSidebarPrefs();
  state.boardEnabled = true;
  state.moduleNavs = [{ key: "meetings", path: "/meetings", icon: "users", label: () => "会议", after: "kb" }];
  state.extensionPages = [
    { extension: "homeassistant", extension_name: "Home Assistant", id: "home", title: "家", placement: "nav_page", icon: "home" },
    { extension: "qinlin", extension_name: "亲邻开门", id: "qinlin-door", title: "亲邻开门", placement: "nav_page", icon: "lock" },
    { extension: "profilepilot", extension_name: "ProfilePilot", id: "profilepilot", title: "ProfilePilot", placement: "nav_page", icon: "window" },
  ];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("default omitted sidebar tabs", () => {
  it("hides qinlin, profilepilot, workspace-board, review-center, and meetings from sidebar and More while keeping 家 and full catalog intact", async () => {
    // Even if user preferences explicitly mark all 5 tabs as shown, they stay omitted from sidebar & More.
    for (const key of DEFAULT_OMITTED_NAV_PAGES) setPageShown(key, true);
    setPageShown("p:homeassistant/home", true);

    let nav: ReturnType<typeof useNavPages> | undefined;
    function Probe() {
      nav = useNavPages(false);
      return null;
    }

    act(() => root.render(<Probe />));
    await flush();

    expect(nav).toBeDefined();
    const visibleKeys = new Set([...nav!.pages.map((p) => p.k), ...nav!.more.map((p) => p.k)]);
    const catalogKeys = new Set(nav!.all.map((p) => p.k));

    // 家 remains visible in the sidebar.
    expect(nav!.pages.some((p) => p.k === "p:homeassistant/home")).toBe(true);

    // All 5 requested tabs are hidden from both sidebar sections and More.
    for (const hiddenKey of [
      "p:qinlin/qinlin-door",
      "p:profilepilot/profilepilot",
      "workspace-board",
      "review-center",
      "meetings",
    ]) {
      expect(visibleKeys.has(hiddenKey), `expected ${hiddenKey} to be omitted from sidebar and More`).toBe(false);
      // Still present in `all` so direct routes and ⌘K search stay intact.
      expect(catalogKeys.has(hiddenKey), `expected ${hiddenKey} to remain in full catalog`).toBe(true);
    }

    // Protected settings entry is never omitted.
    expect(withDefaultOmittedNavPages(new Set()).has("settings")).toBe(false);
  });
});
