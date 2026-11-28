// @vitest-environment jsdom
// Pending-review / conclusion card rendering tests: covers (1) rich conclusion with evidence, caveats, and clickable
// PR/report/conversation links, (2) long conclusion collapsed by default with expand/collapse toggle, (3) empty
// conclusion showing "暂无结论" instead of blank space, and (4) historical/already-accepted tasks with missing fields.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { askRow, getFeedState } from "../../lib/feed";
import { getState } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";

const openAgent = vi.hoisted(() => vi.fn());
const openTask = vi.hoisted(() => vi.fn());
vi.mock("../../lib/handoff", async (orig) => ({ ...(await orig<typeof import("../../lib/handoff")>()), openAgent, openTask }));

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));

import { AcceptRow } from "./Brief";
import { NeedsYouBody } from "./Tasks";
// Preload the lazy conclusion chunk once so synchronous renders in tests resolve on the next microtask flush.
await import("./ReviewConclusion");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = () => act(async () => {
  for (let i = 0; i < 4; i++) await Promise.resolve();
});

const ASKED = "2026-11-27T02:00:00Z";
const NOW = "2026-11-27T12:07:00Z";

let host: HTMLDivElement;
let root: Root;
const beforeTodos = getState().todos;

beforeEach(() => {
  api.mockReset();
  openAgent.mockReset();
  openTask.mockReset();
  getState().todos = [];
  getFeedState().feeds = {};
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  getState().todos = beforeTodos;
});

function makeDeployedTodo(patch: Partial<Todo> = {}): { todo: Todo; ask: TodoAsk } {
  const ask: TodoAsk = { verdict: "✅ 做完了：已部署，按下面验收", asked_at: ASKED };
  const todo: Todo = {
    id: "todo_herdr",
    title: "Herdr 看不到 Persona 启动",
    origin: "conv_main",
    created_at: ASKED,
    updated_at: NOW,
    ask,
    ...patch,
  };
  return { todo, ask };
}

describe("pending-review card inline conclusion", () => {
  it("renders conclusion summary, evidence, caveats, and clickable PR/report/conversation links without clicking Open", async () => {
    const { todo, ask } = makeDeployedTodo({
      pr_url: "https://github.com/nwverse/persona/pull/1088",
      agents: [{ machine_id: "mac-a", session_id: "ag-42", linked_at: ASKED, released_at: NOW, title: "Herdr 排查" }],
      supervision: {
        supervisor: "conv_main",
        state: "accepted",
        done_when: ["修复探测路径", "回归单测通过", "确认重启后恢复"],
        criteria: [
          { criterion: "修复探测路径", state: "met", evidence: "补齐 ~/.herdr/runtime 扫描，见 [验证报告](https://reports.example.com/herdr-check)" },
          { criterion: "回归单测通过", state: "met", evidence: "vitest 24/24 pass" },
          { criterion: "确认重启后恢复", state: "not_met", evidence: "待本机实际重启一次确认" },
        ],
        reviews: [{
          at: NOW,
          verdict: "accepted",
          note: "已修复 Herdr 识别不到 Persona 启动的问题：补齐进程名与端口匹配。",
        }],
      },
    });
    getState().todos = [todo];
    await act(async () => {
      root.render(
        <NeedsYouBody item={{ kind: "task", key: `task:${todo.id}`, todo, status: "follow_up", asks: [], countsOpen: true }} />,
      );
      await import("./ReviewConclusion");
    });
    await flush();
    const block = host.querySelector('[data-testid="review-conclusion"]')!;
    expect(block).not.toBeNull();
    expect(block.textContent).toContain("已修复 Herdr 识别不到 Persona 启动的问题");
    expect(block.textContent).toContain("2/3");
    expect(block.textContent).toContain("确认重启后恢复");
    expect(host.querySelector('[data-testid="review-conclusion-empty"]')).toBeNull();
    // Clicking Expand reveals the full evidence & caveat details when the 3 lines exceed the compact preview budget
    const expand = host.querySelector<HTMLButtonElement>('[data-testid="conclusion-expand-toggle"]');
    if (expand) {
      act(() => expand.click());
    }
    expect(block.textContent).toContain("vitest 24/24 pass");
    expect(block.textContent).toContain("待本机实际重启一次确认");

    // Clickable PR, report, and conversation links
    const pr = host.querySelector<HTMLAnchorElement>('[data-conclusion-link="pr"]')!;
    const report = host.querySelector<HTMLAnchorElement>('[data-conclusion-link="report"]')!;
    const conv = host.querySelector<HTMLAnchorElement>('[data-conclusion-link="conversation"]')!;
    expect(pr.getAttribute("href")).toBe("https://github.com/nwverse/persona/pull/1088");
    expect(pr.textContent).toContain("PR #1088");
    expect(report.getAttribute("href")).toBe("https://reports.example.com/herdr-check");
    expect(report.textContent).toContain("验证报告");
    expect(conv.textContent).toContain("对话");

    act(() => conv.click());
    expect(openAgent).toHaveBeenCalledWith("mac-a", "ag-42");
    expect(openTask).not.toHaveBeenCalled();

    // Still offers Open and Accept buttons
    const buttons = [...host.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(buttons).toContain("打开");
    expect(buttons).toContain("通过");
    expect(ask.asked_at).toBe(ASKED);
  });

  it("folds overly long conclusions by default and expands/collapses on click", async () => {
    const tailLine = "第五行尾注：已完成所有灰度环境日志比对与回滚演练。";
    const { todo, ask } = makeDeployedTodo({
      supervision: {
        supervisor: "conv_main",
        state: "accepted",
        reviews: [{
          at: NOW,
          verdict: "accepted",
          note: [
            "第一行结论：修复了 Herdr 看不到 Persona 启动的探测逻辑。",
            "第二行结果：新增进程探测回退链，耗时从 3.2s 降到 120ms。",
            "第三行验证：覆盖 macOS 与 Linux 双路径，28/28 用例全部通过。",
            "第四行风险：旧版 Herdr 需升级至 0.9.2 以上才能生效。",
            tailLine,
          ].join("\n"),
        }],
      },
    });
    act(() => root.render(<AcceptRow stacked todo={todo} row={askRow(todo, ask, Date.parse(NOW))} />));
    await flush();

    const block = host.querySelector('[data-testid="review-conclusion"]')!;
    expect(block.getAttribute("data-conclusion-collapsed")).toBe("true");
    expect(block.textContent).toContain("第一行结论");
    expect(block.textContent).not.toContain(tailLine);

    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="conclusion-expand-toggle"]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.textContent).toBe("展开");

    act(() => toggle.click());
    expect(block.getAttribute("data-conclusion-collapsed")).toBe("false");
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(toggle.textContent).toBe("收起");
    expect(block.textContent).toContain(tailLine);

    act(() => toggle.click());
    expect(block.getAttribute("data-conclusion-collapsed")).toBe("true");
    expect(block.textContent).not.toContain(tailLine);
  });

  it("shows '暂无结论' instead of blank space when conclusion is missing", async () => {
    const { todo, ask } = makeDeployedTodo({
      done_reason: "验收通过",
      supervision: {
        supervisor: "conv_main",
        state: "accepted",
        done_when: ["A", "B", "C", "D", "E"],
        criteria: [
          { criterion: "A", state: "met" },
          { criterion: "B", state: "met" },
          { criterion: "C", state: "met" },
          { criterion: "D", state: "met" },
          { criterion: "E", state: "met" },
        ],
        reviews: [{ at: NOW, verdict: "accepted" }],
      },
    });
    act(() => root.render(<AcceptRow stacked todo={todo} row={askRow(todo, ask, Date.parse(NOW))} />));
    await flush();

    expect(host.querySelector('[data-testid="review-conclusion"]')).toBeNull();
    expect(host.querySelector('[data-testid="review-conclusion-empty"]')?.textContent).toBe("暂无结论");
  });

  it("renders historical already-accepted tasks with missing fields safely without throwing", async () => {
    const legacyTodo: Todo = {
      id: "todo_legacy_done",
      title: "历史已验收任务",
      done_at: NOW,
      created_at: ASKED,
      updated_at: NOW,
    };
    act(() => root.render(
      <AcceptRow stacked todo={legacyTodo} row={{ id: legacyTodo.id, title: legacyTodo.title, waited_s: 3600 }} />,
    ));
    await flush();
    expect(host.textContent).toContain("历史已验收任务");
    expect(host.querySelector('[data-testid="review-conclusion-empty"]')?.textContent).toBe("暂无结论");
  });

  it("never silently line-clamps non-collapsible short text, wires aria-controls, and keeps caveats visible under long summaries", async () => {
    const shortTodo = makeDeployedTodo({
      supervision: { supervisor: "conv_main", state: "accepted", reviews: [{ at: NOW, verdict: "accepted", note: "已修复启动探测，单测全绿。" }] },
    });
    act(() => root.render(<AcceptRow stacked todo={shortTodo.todo} row={askRow(shortTodo.todo, shortTodo.ask, Date.parse(NOW))} />));
    await flush();
    expect(host.querySelector('[data-testid="conclusion-expand-toggle"]')).toBeNull();
    for (const p of host.querySelectorAll('[data-testid="review-conclusion"] p')) {
      expect(p.className).not.toMatch(/line-clamp-/);
    }

    // 115-char Chinese single line + caveat: must be collapsible, clamp <= 3 total lines, keep caveat visible, and link aria-controls
    const longCjk = "已完成待验收卡内联结论展示改造并补齐三语文案与单元测试覆盖验证逻辑".repeat(4).slice(0, 115);
    const longTodo = makeDeployedTodo({
      supervision: {
        supervisor: "conv_main",
        state: "accepted",
        done_when: ["核心修复", "本机复核"],
        criteria: [
          { criterion: "核心修复", state: "met" },
          { criterion: "本机复核", state: "not_met", evidence: "待重启确认" },
        ],
        reviews: [{ at: NOW, verdict: "accepted", note: longCjk }],
      },
    });
    act(() => root.render(<AcceptRow stacked todo={longTodo.todo} row={askRow(longTodo.todo, longTodo.ask, Date.parse(NOW))} />));
    await flush();
    const container = host.querySelector<HTMLElement>('[data-testid="review-conclusion"]')!;
    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="conclusion-expand-toggle"]')!;
    expect(toggle).not.toBeNull();
    expect(toggle.getAttribute("aria-controls")).toBe(container.id);
    expect(container.textContent).toContain("待重启确认");
    const lines = [...container.querySelectorAll("p")];
    expect(lines.length).toBeLessThanOrEqual(3);
    // 2 or 3 preview lines use line-clamp-2/line-clamp-1 (never line-clamp-3 per paragraph)
    expect(lines.some((p) => p.className.includes("line-clamp-3"))).toBe(false);
    act(() => toggle.click());
    expect(container.textContent).toContain(longCjk);
  });

  it("resolves conversation feed in AcceptRow when caller omits feed prop and rejects supervision chatter / interrupted receipts", async () => {
    const { todo, ask } = makeDeployedTodo();
    getState().todos = [todo];
    getFeedState().feeds[todo.origin!] = [
      { id: "r-chatter", conversation: todo.origin!, at: ASKED, kind: "review", ref: todo.id, body: { verdict: "accepted", note: "督办：已验收，验收标准 3 条全部满足" } },
      { id: "r-int", conversation: todo.origin!, at: ASKED, kind: "receipt", ref: todo.id, body: { state: "interrupted", summary: "HTTP 529 overloaded_error" } },
    ];
    act(() => root.render(<AcceptRow stacked row={askRow(todo, ask, Date.parse(NOW))} />));
    await flush();
    expect(host.querySelector('[data-testid="review-conclusion-empty"]')?.textContent).toBe("暂无结论");
    expect(host.textContent).not.toContain("HTTP 529");
    expect(host.textContent).not.toContain("督办：已验收");

    // Once a real done receipt arrives, AcceptRow picks it up automatically via useFeed even without an explicit feed prop.
    getFeedState().feeds[todo.origin!] = [
      { id: "r-ok", conversation: todo.origin!, at: NOW, kind: "receipt", ref: todo.id, body: { state: "done", summary: "早报回流结论：已修复并验证通过" } },
    ];
    act(() => root.render(<AcceptRow stacked row={askRow(todo, ask, Date.parse(NOW))} />));
    await flush();
    expect(host.querySelector('[data-testid="review-conclusion"]')?.textContent).toContain("早报回流结论：已修复并验证通过");
  });

  it("WaitingTaskRow blocks API errors and in-progress tool steps from rendering as conclusions (Trap C)", async () => {
    const pendingTodo: Todo = {
      id: "todo_wait_err",
      title: "待验收报错任务",
      origin: "conv_main",
      created_at: ASKED,
      updated_at: NOW,
      agents: [{ machine_id: "mac-a", session_id: "ag-err", linked_at: ASKED }],
      supervision: { supervisor: "conv_main", state: "pending_review" },
    };
    const beforeSessions = getState().sessions;
    getState().todos = [pendingTodo];
    getState().sessions = {
      "mac-a": [{ machine_id: "mac-a", session_id: "ag-err", state: "idle", status: "idle", last_text: "API Error: 529 overloaded_error", updated_at: NOW } as never],
    };
    try {
      act(() => root.render(
        <NeedsYouBody item={{ kind: "task", key: `task:${pendingTodo.id}`, todo: pendingTodo, status: "follow_up", asks: [], countsOpen: true }} />,
      ));
      await flush();
      expect(host.querySelector('[data-testid="review-conclusion-empty"]')?.textContent).toBe("暂无结论");
      expect(host.textContent).not.toContain("API Error: 529");
    } finally {
      getState().sessions = beforeSessions;
    }
  });
});
