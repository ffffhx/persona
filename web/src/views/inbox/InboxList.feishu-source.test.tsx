// @vitest-environment jsdom
// Unifies built-in Lark ("lark" / "larkcli") and the LarkAgentX connector ("larkx") under a single "飞书" chip:
// no duplicate "飞书（LarkAgentX）" chip in the filter toolbar, clicking "飞书" shows both classes of Lark items,
// non-Lark sources and kind chips remain untouched, and a saved `inbox.source = "larkx"` preference migrates cleanly.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const hub = vi.hoisted(() => ({ items: [] as unknown[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => {
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [{ id: "a1", email: "work@example.com" }] });
    if (path.startsWith("/inbox?")) return Promise.resolve({ items: hub.items });
    return Promise.resolve({});
  },
}));

vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});

import { InboxList } from "./InboxList";
import { resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mixedItems = (): InboxItem[] => [
  {
    id: "lark:chat1:1", source: "lark", kind: "dm", account: "feishu", account_name: "飞书",
    title: "示例甲", preview: "基础飞书私聊", count: 1, updated_at: "2026-11-27T04:00:00Z", tier: "action",
    version: "v1", lark: { feed_id: "chat1", is_group: false },
  },
  {
    id: "larkcli:chat2:1", source: "larkcli", kind: "mention", account: "larkcli", account_name: "飞书 · 我的消息",
    title: "项目群", preview: "@我 看下方案", count: 1, updated_at: "2026-11-27T04:05:00Z", tier: "action",
    version: "v2", connector: { thread: "t-cli", label: "@我" },
  },
  {
    id: "larkx:chat3:1", source: "larkx", kind: "dm", account: "larkx", account_name: "飞书（LarkAgentX）",
    title: "示例乙", preview: "插件飞书私聊", count: 1, updated_at: "2026-11-27T04:10:00Z", tier: "action",
    version: "v3", connector: { thread: "t-larkx" },
  },
  {
    id: "mail:a1:t1:1", source: "mail", kind: "mail", account: "a1", account_name: "work@example.com",
    title: "周报汇总", preview: "请查收", count: 1, updated_at: "2026-11-27T04:15:00Z", tier: "action",
    version: "v4", mail: { account_id: "a1", mailbox: "INBOX", uids: [1] },
  },
  {
    id: "sms:1", source: "sms", kind: "dm", account: "sms", account_name: "短信",
    title: "快递通知", preview: "取件码 1234", count: 1, updated_at: "2026-11-27T04:20:00Z", tier: "action",
    version: "v5", connector: { thread: "sms-1" },
  },
];

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const toolbarChips = () => [...host.querySelectorAll<HTMLButtonElement>('[role="toolbar"] button[aria-pressed]')];
const chipByText = (text: string) => toolbarChips().find((b) => b.textContent?.trim() === text);
const rowIds = () => [...host.querySelectorAll<HTMLElement>("[data-item]")].map((r) => r.dataset.item);

beforeEach(() => {
  hub.items = mixedItems();
  localStorage.clear();
  resetInboxForTests();
  resetMailForTests();
  vi.stubGlobal("CSS", { escape: (v: string) => v });
  Element.prototype.scrollIntoView = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("Inbox single Lark source filter", () => {
  it("renders only one 飞书 chip, shows both Lark and LarkAgentX items together, and leaves other filters intact", async () => {
    act(() => root.render(<InboxList />));
    await flush();

    const labels = toolbarChips().map((b) => b.textContent?.trim());
    expect(labels.filter((l) => l?.includes("飞书"))).toEqual(["飞书"]);
    expect(labels).toEqual(["全部", "飞书", "work", "短信", "@我", "私聊", "群聊", "机器人", "文档评论", "邮件", "Agent"]);

    await act(async () => chipByText("飞书")!.click());
    await flush();
    expect(chipByText("飞书")!.getAttribute("aria-pressed")).toBe("true");
    expect(rowIds()).toEqual(["larkx:chat3:1", "larkcli:chat2:1", "lark:chat1:1"]);

    // Combining with kind filter (@我 / 私聊) still narrows within Feishu
    await act(async () => chipByText("私聊")!.click());
    await flush();
    expect(rowIds()).toEqual(["larkx:chat3:1", "lark:chat1:1"]);

    // Switching to SMS or Mail works independently
    await act(async () => chipByText("私聊")!.click());
    await act(async () => chipByText("短信")!.click());
    await flush();
    expect(rowIds()).toEqual(["sms:1"]);

    await act(async () => chipByText("work")!.click());
    await flush();
    expect(rowIds()).toEqual(["mail:a1:t1:1"]);
  });

  it("preserves a previously selected larkx filter in localStorage by normalizing it to feishu", async () => {
    localStorage.setItem("inbox.source", "larkx");
    act(() => root.render(<InboxList />));
    await flush();

    expect(localStorage.getItem("inbox.source")).toBe("feishu");
    expect(chipByText("飞书")!.getAttribute("aria-pressed")).toBe("true");
    expect(rowIds()).toEqual(["larkx:chat3:1", "larkcli:chat2:1", "lark:chat1:1"]);

    // Clicking 飞书 again cleanly toggles off back to 全部
    await act(async () => chipByText("飞书")!.click());
    await flush();
    expect(localStorage.getItem("inbox.source")).toBeNull();
    expect(chipByText("全部")!.getAttribute("aria-pressed")).toBe("true");
    expect(rowIds()).toHaveLength(5);
  });
});
