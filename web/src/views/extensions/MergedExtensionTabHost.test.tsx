// @vitest-environment jsdom
import { act, useContext, useLayoutEffect } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "../../lib/extension-ui-slots";
import { MergedExtensionTabHost, resetMergedTabMemory } from "./MergedExtensionTabHost";
import { MergedTabsContext } from "./merged-tabs-context";

const data = vi.hoisted(() => ({
  haTab: "home",
  haChoose: vi.fn(),
  haIncludeTabs: true,
}));

function MockExtension({
  extension,
  ui,
  onFullViewport,
}: Record<string, unknown>) {
  const ext = String(extension);
  const page = String(ui);
  const fullViewport = onFullViewport as ((active: boolean) => void) | undefined;
  const mergedTabs = useContext(MergedTabsContext);

  useLayoutEffect(() => {
    if (ext === "qinlin") {
      fullViewport?.(true);
      return () => fullViewport?.(false);
    }
    if (ext === "homeassistant" && mergedTabs) {
      if (!data.haIncludeTabs) {
        mergedTabs.reportTabs(null);
        return;
      }
      mergedTabs.reportTabs({
        tabs: {
          name: "tab",
          value: data.haTab,
          action: { id: "tab" },
          items: [
            { value: "home", title: "全屋" },
            { value: "area:kitchen", title: "厨房" },
            { value: "activity", title: "动态" },
            { value: "automations", title: "自动化" },
          ],
        },
        value: data.haTab,
        onChoose: (next) => {
          data.haTab = next;
          data.haChoose(next);
        },
      });
    }
  }, [ext, page, mergedTabs, fullViewport]);

  return (
    <div data-mock-extension={`${ext}/${page}`}>
      {ext === "homeassistant" ? `HA:${data.haTab}` : "QINLIN:DOORS"}
    </div>
  );
}

const QINLIN_PLACE: UIPlace = {
  extension: "qinlin",
  extension_name: "亲邻开门",
  id: "qinlin-door",
  title: "亲邻开门",
  placement: "nav_page",
  icon: "lock",
  web_bundle: { tier: "privileged", entry: "index.html" },
};

const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });

let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;

beforeEach(() => {
  resetMergedTabMemory();
  data.haTab = "home";
  data.haChoose.mockReset();
  data.haIncludeTabs = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("MergedExtensionTabHost (家 + 亲邻开门)", () => {
  it("merges 亲邻开门 into 家's unified tab bar and switches cleanly without remounting HA", async () => {
    const onFullViewport = vi.fn();
    act(() => root.render(
      <MergedExtensionTabHost
        extension="homeassistant"
        ui="home"
        title="家"
        companionPlace={QINLIN_PLACE}
        onFullViewport={onFullViewport}
        renderExtension={MockExtension}
      />,
    ));
    await flush();

    expect(onFullViewport).toHaveBeenCalledWith(true);
    const tabs = () => [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
    expect(tabs().map((el) => el.textContent?.trim())).toEqual(["全屋", "厨房", "动态", "自动化", "亲邻开门"]);
    expect(tabs()[0]!.getAttribute("aria-selected")).toBe("true");

    // Primary HA pane is visible, companion Qinlin pane is lazily mounted on first click.
    expect(host.querySelector('[data-merged-pane="primary"]')?.classList.contains("hidden")).toBe(false);
    expect(host.querySelector('[data-merged-pane="companion"]')).toBeNull();

    // Click 亲邻开门 tab -> mounts and shows Qinlin sandbox pane, hides HA pane without unmounting it.
    act(() => tabs()[4]!.click());
    await flush();
    expect(tabs()[4]!.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-merged-pane="primary"]')?.classList.contains("hidden")).toBe(true);
    const companionPane = host.querySelector('[data-merged-pane="companion"]')!;
    expect(companionPane).not.toBeNull();
    expect(companionPane.classList.contains("hidden")).toBe(false);
    expect(companionPane.textContent).toContain("QINLIN:DOORS");

    // Click 厨房 tab -> switches back to HA pane and invokes HA's tab action.
    act(() => tabs()[1]!.click());
    await flush();
    expect(data.haChoose).toHaveBeenCalledWith("area:kitchen");
    expect(host.querySelector('[data-merged-pane="primary"]')?.classList.contains("hidden")).toBe(false);
    expect(host.querySelector('[data-merged-pane="companion"]')?.classList.contains("hidden")).toBe(true);
  });

  it("keeps 亲邻开门 accessible via fallback tab bar even when HA has not reported tabs", async () => {
    data.haIncludeTabs = false;
    act(() => root.render(
      <MergedExtensionTabHost
        extension="homeassistant"
        ui="home"
        title="家"
        companionPlace={QINLIN_PLACE}
        renderExtension={MockExtension}
      />,
    ));
    await flush();

    const tabs = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
    expect(tabs.map((el) => el.textContent?.trim())).toEqual(["家", "亲邻开门"]);

    act(() => tabs[1]!.click());
    await flush();
    expect(host.querySelector('[data-merged-pane="companion"]')?.textContent).toContain("QINLIN:DOORS");
  });

  it("opens directly on 亲邻开门 when requested via route state", async () => {
    act(() => root.render(
      <MergedExtensionTabHost
        extension="homeassistant"
        ui="home"
        title="家"
        state="tab=qinlin"
        companionPlace={QINLIN_PLACE}
        renderExtension={MockExtension}
      />,
    ));
    await flush();

    expect(host.querySelector('[data-merged-pane="primary"]')?.classList.contains("hidden")).toBe(true);
    expect(host.querySelector('[data-merged-pane="companion"]')?.classList.contains("hidden")).toBe(false);
  });
});
