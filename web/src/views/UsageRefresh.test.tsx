// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { api, ApiError } from "../lib/api";
import { useUsageWindows } from "../lib/usage-windows";
import { UsageBars } from "./UsageBars";
import { UsageRefresh } from "./UsageRefresh";

vi.mock("../lib/api", async (original) => ({ ...(await original<typeof import("../lib/api")>()), api: vi.fn() }));

function Card() {
  return <><UsageBars accounts={useUsageWindows()} /><UsageRefresh /></>;
}

for (const width of [390, 1280]) {
  it(`updates the rendered card and coalesces taps at ${width}px`, async () => {
    vi.useFakeTimers();
    vi.stubGlobal("innerWidth", width);
    const host = document.createElement("div");
    const root = createRoot(host);
    let state = "running";
    let posts = 0;
    const at = new Date().toISOString();
    const account = { id: "deepseek", name: "DeepSeek", provider: "claude", sampled_at: at, windows: [], balance: { available: true, currency: "CNY", total: "7.50" } };
    vi.mocked(api).mockImplementation(async (path, init) => {
      if (path === "/usage/windows") return { accounts: [] };
      if (init?.method === "POST") { posts++; state = "running"; }
      return { round: { status: state, finished_at: at, errors: [{ source: "DeepSeek", stage: "key", code: "EXIT_17" }] },
        ...(state === "success" && { accounts: [account], version: "new" }) };
    });
    try {
      await act(async () => root.render(<Card />));
      const button = () => Array.from(host.querySelectorAll("button")).find(b => b.textContent === "立即刷新" || b.getAttribute("aria-label") === "采样中")!;
      expect(button().disabled).toBe(true); // a different device already started it
      expect(button().getAttribute("aria-busy")).toBe("true");
      expect(button().textContent).toBe("");
      expect(button().querySelector(".busy-motion")).not.toBeNull();
      button().click();
      expect(posts).toBe(0);
      state = "idle";
      await act(async () => { await vi.advanceTimersByTimeAsync(750); });
      expect(button().disabled).toBe(false);
      expect(button().getAttribute("aria-busy")).toBeNull();
      expect(button().textContent).toBe("立即刷新");
      expect(button().querySelector(".busy-motion")).toBeNull();
      await act(async () => { button().click(); button().click(); });
      expect(button().disabled).toBe(true);
      expect(button().getAttribute("aria-busy")).toBe("true");
      expect(button().getAttribute("aria-label")).toBe("采样中");
      expect(button().textContent).toBe("");
      expect(button().querySelector(".busy-motion")).not.toBeNull();
      expect(posts).toBe(1);
      state = "success";
      await act(async () => { await vi.advanceTimersByTimeAsync(750); });
      expect(button().textContent).toBe("立即刷新");
      expect(button().querySelector(".busy-motion")).toBeNull();
      expect(host.textContent).toContain("采样成功");
      expect(host.textContent).toContain("7.50");
      await act(async () => button().click());
      state = "failed";
      await act(async () => { await vi.advanceTimersByTimeAsync(750); });
      host.querySelector("summary")!.click();
      expect(host.querySelector("details")?.open).toBe(true);
      expect(host.textContent).toContain("DeepSeek · 取钥 · EXIT_17");
    } finally {
      act(() => root.unmount());
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });
}

it("backs off idle polling from 5s to 60s and still polls on visibility restore", async () => {
  vi.useFakeTimers();
  const host = document.createElement("div");
  const root = createRoot(host);
  let gets = 0;
  const at = new Date().toISOString();
  vi.mocked(api).mockImplementation(async (path, init) => {
    if (path === "/usage/windows") return { accounts: [] };
    if (String(path).startsWith("/usage/refresh") && init?.method !== "POST") gets++;
    return { round: { status: "idle", finished_at: at }, version: "v1" };
  });
  try {
    await act(async () => root.render(<UsageRefresh />));
    expect(gets).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(gets).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(54_000); });
    expect(gets).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1_000); });
    expect(gets).toBe(2);
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(gets).toBe(3);
  } finally {
    act(() => root.unmount());
    vi.useRealTimers();
  }
});

it("hides cleanly when reporter is unavailable or unauthorized (403/404) without persistent errors", async () => {
  vi.useFakeTimers();
  const host = document.createElement("div");
  const root = createRoot(host);
  try {
    vi.mocked(api).mockResolvedValueOnce({ round: { status: "unavailable" } });
    await act(async () => root.render(<UsageRefresh />));
    expect(host.textContent).toBe("");
    expect(host.querySelector("button")).toBeNull();
    act(() => root.unmount());

    const root2 = createRoot(host);
    vi.mocked(api).mockRejectedValueOnce(new ApiError(403, "forbidden", {}));
    await act(async () => root2.render(<UsageRefresh />));
    expect(host.textContent).toBe("");
    expect(host.querySelector("button")).toBeNull();
    act(() => root2.unmount());

    const root3 = createRoot(host);
    vi.mocked(api).mockRejectedValueOnce(new Error("offline"));
    await act(async () => root3.render(<UsageRefresh />));
    expect(host.textContent).toBe("");
    expect(host.querySelector("button")).toBeNull();
    act(() => root3.unmount());
  } finally {
    vi.useRealTimers();
  }
});
