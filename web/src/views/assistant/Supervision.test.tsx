// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { Todo } from "../../lib/todos";
import { makeSessionLookup } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { Icon } from "../../ui/icons";
import { FeedLineView } from "./Tasks";
import { LatestReport, ReviewBadge } from "./Supervision";
import { ReviewChecklist } from "../Todos";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

let renderSeq = 0;
function renderExpandedChecklist(t: Todo, lookup?: ReturnType<typeof makeSessionLookup>): string {
  act(() => root.render(<ReviewChecklist key={++renderSeq} todo={t} lookup={lookup} />));
  const toggle = host.querySelector<HTMLButtonElement>('[data-testid="review-details-toggle"]');
  expect(toggle?.getAttribute("aria-expanded")).toBe("false");
  // Collapsed by default: supervision process text stays hidden until expanded.
  expect(host.querySelector('[data-testid="review-details-body"]')).toBeNull();
  act(() => toggle!.click());
  expect(toggle?.getAttribute("aria-expanded")).toBe("true");
  return host.innerHTML;
}

const todo: Todo = {
  id: "todo_1",
  title: "部署 hub",
  created_at: "2026-11-05T08:00:00Z",
  updated_at: "2026-11-05T08:00:00Z",
  supervision: {
    supervisor: "main",
    done_when: ["PR 合并到 master", "浅色 / 深色截图贴进 PR"],
    expect_minutes: 30,
    state: "rework",
    round: 1,
    reviews: [{ at: "2026-11-05T09:00:00Z", verdict: "rework", round: 1, note: "补深色截图",
      checks: [{ criterion: "PR 合并到 master", met: true, evidence: "pull/901 merged" }, { criterion: "浅色 / 深色截图贴进 PR", met: false, evidence: "只有浅色" }] }],
  },
};

describe("a supervised task", () => {
  it("folds supervision process text under Details by default and reveals evidence, timestamp and reporter when expanded", () => {
    const live: Todo = { ...todo, supervision: {
      supervisor: "main", done_when: todo.supervision!.done_when,
      criteria: [
        { criterion: "PR 合并到 master", state: "met", evidence: "pull/7 merged", at: "2026-11-10T09:00:00Z", by: "agent:box/s1" },
        { criterion: "浅色 / 深色截图贴进 PR", state: "pending" },
      ],
    } };
    const collapsed = renderToStaticMarkup(<ReviewChecklist todo={live} />);
    expect(collapsed).toContain("详情");
    expect(collapsed).not.toContain("督办中");
    expect(collapsed).not.toContain("验收标准");
    expect(collapsed).not.toContain("pull/7 merged");

    const html = renderExpandedChecklist(live);
    expect(html).toContain("督办中");
    expect(html).toContain("1/2");
    expect(html).toContain("pull/7 merged");
    expect(html).toContain('datetime="2026-11-10T09:00:00Z"');
    expect(html).toContain("agent:box/s1");
    expect(html).toContain('aria-label="还没验收"');
  });
  it.each([
    "agent:box/s1", "supervisor:main", "judge",
  ])("keeps the %s evidence attribution in the existing task detail without new labels", (by) => {
    const detail: Todo = { ...todo, supervision: {
      supervisor: "main", done_when: ["Tests pass"],
      criteria: [{ criterion: "Tests pass", state: "met", evidence: "go test: PASS", at: "2026-11-11T01:00:00Z", by }],
    } };
    const html = renderExpandedChecklist(detail);
    expect(html).toContain(by);
    expect(html).toContain("go test: PASS");
    expect(html).toContain('datetime="2026-11-11T01:00:00Z"');
  });
  it("keeps the upstream parked explanation beside the persisted criterion when expanded", () => {
    const html = renderExpandedChecklist({ ...todo, supervision: {
      supervisor: "main", done_when: ["Tests pass"], state: "parked",
      parked: { reason: "Waiting for the external release", until: "2026-11-14T09:00:00Z", waiting_on: "external_event", count: 1 },
      criteria: [{ criterion: "Tests pass", state: "met", evidence: "go test: PASS", by: "agent:box/s1", at: "2026-11-11T01:00:00Z" }],
    } });
    expect(html).toContain('data-testid="review-parked"');
    expect(html).toContain("Waiting for the external release");
    expect(html).toContain("go test: PASS");
    expect(html).toContain("agent:box/s1");
    expect(html).toContain('datetime="2026-11-11T01:00:00Z"');
  });
  it("does not display stale parked metadata while the task's Agent is working", () => {
    const live: Todo = { ...todo, agents: [{ machine_id: "demo", session_id: "worker", linked_at: "2026-11-11T00:00:00Z" }],
      supervision: { supervisor: "main", state: "parked", done_when: ["Tests pass"],
        parked: { reason: "Earlier external wait", until: "2026-11-18T09:00:00Z", waiting_on: "someone_else", count: 1 } } };
    const lookup = makeSessionLookup([{ machine_id: "demo", session_id: "worker", state: "working", status: "working" } as Session]);
    const html = renderExpandedChecklist(live, lookup);
    expect(html).toContain('data-testid="review-checklist"');
    expect(html).not.toContain('data-task-wait-info=');
    expect(html).not.toContain("Earlier external wait");
  });
  it("tints accepted work green but keeps reviews requiring user input neutral", () => {
    const accepted = renderToStaticMarkup(<ReviewBadge todo={{ ...todo, done_at: "2026-11-05T10:00:00Z", supervision: { ...todo.supervision!, state: "accepted" } }} />);
    expect(accepted).toContain("bg-green-tint text-green");
    const pending = renderToStaticMarkup(<ReviewBadge todo={{ ...todo, supervision: { ...todo.supervision!, state: "needs_user" } }} />);
    expect(pending).toContain("bg-field text-orange");
    expect(pending).not.toContain("bg-orange-tint");
  });

  it("shows its review state and the criteria met on its card", () => {
    const html = renderToStaticMarkup(<ReviewBadge todo={todo} />);
    expect(html).toContain("返工第 1 轮");
    expect(html).toContain("1/2");
    expect(renderToStaticMarkup(<ReviewBadge todo={{ ...todo, supervision: undefined }} />)).toBe("");
  });

  it("lists each criterion with its evidence or gap when expanded without showing it by default", () => {
    const collapsed = renderToStaticMarkup(<ReviewChecklist todo={todo} />);
    expect(collapsed).not.toContain("验收标准");
    expect(collapsed).not.toContain("督办说明：补深色截图");
    const html = renderExpandedChecklist(todo);
    expect(html).toContain("验收标准");
    expect(html).toContain("预计 30 分钟");
    expect(html).toContain('aria-label="达成"');
    expect(html).toContain('aria-label="缺口"');
    expect(html).toContain("只有浅色");
    expect(html).toContain("督办说明：补深色截图");
  });

  it("keeps the existing unchecked minus for a legacy criterion added after acceptance", () => {
    const html = renderExpandedChecklist({ ...todo, supervision: {
      ...todo.supervision!, state: "accepted",
      reviews: [{ at: "2026-11-05T09:00:00Z", verdict: "accepted", checks: [{ criterion: todo.supervision!.done_when![0], met: true }] }],
    } });
    expect(html).toContain('aria-label="验收后追加，未单独核对"');
    expect(html).toContain(renderToStaticMarkup(<Icon name="minus" size={13} stroke={2.4} />));
    expect(html).toContain("1/1");
  });

  it("shows the agent's one-sentence conclusion by default and folds full markdown detail under Details (#3181)", () => {
    const progress = { kind: "progress" as const, text: "Ran the **migration**: - 41 tables moved", line: "迁移跑完", detail: "Ran the **migration**:\n\n- 41 tables moved\n- `orders` needs a backfill", at: "2026-11-05T09:00:00Z" };
    act(() => root.render(<LatestReport todo={{ ...todo, supervision: { ...todo.supervision!, progress } }} />));
    expect(host.innerHTML).toContain('data-testid="latest-report"');
    expect(host.innerHTML).toContain("迁移跑完");
    expect(host.innerHTML).not.toContain("<strong>migration</strong>");
    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="latest-report-details-toggle"]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(host.innerHTML).toContain("<strong>migration</strong>");
    expect(host.innerHTML).toContain("<li>");
    expect(host.innerHTML).toContain("<code");
    // without a report, nothing
    expect(renderToStaticMarkup(<LatestReport todo={todo} />)).toBe("");
    // over the agent's chat in the task panel: collapsed by default with one-line summary
    const banner = renderToStaticMarkup(<LatestReport todo={{ ...todo, supervision: { ...todo.supervision!, progress } }} banner />);
    expect(banner).toContain('aria-expanded="false"');
    expect(banner).toContain("迁移跑完");
    expect(banner).not.toContain("<strong>migration</strong>");
    expect(renderToStaticMarkup(<LatestReport todo={todo} banner />)).toBe("");
  });

  it("says when no criteria were given once expanded", () => {
    const html = renderExpandedChecklist({ ...todo, supervision: { supervisor: "main", done_when: [] } });
    expect(html).toContain("派活时没写验收标准");
  });

  it("marks a line to a task that cut its turn short", () => {
    const say = (body: Record<string, unknown>): string =>
      renderToStaticMarkup(<FeedLineView item={{ id: "f3", conversation: "main", at: "2026-11-05T09:00:00Z", kind: "routed", ref: "todo_1", body }} />);
    expect(say({ text: "先修测试", interrupted: true })).toContain("打断「");
    expect(say({ text: "先修测试" })).not.toContain("打断「");
    expect(say({ text: "先修测试" })).toContain("对「");
  });

  it("shows the independent review's result under the criteria when expanded, and nothing when none ran", () => {
    expect(renderExpandedChecklist(todo)).not.toContain("auto-review");
    const reviewed = (auto_review: NonNullable<Todo["supervision"]>["auto_review"]): string =>
      renderExpandedChecklist({ ...todo, supervision: { ...todo.supervision!, state: "pending_review", auto_review } });
    const clean = reviewed({ id: "rv_1", state: "clean", count: 2, blocking: 0, findings: "P2 app.ts:3 命名" });
    expect(clean).toContain("独立评审");
    expect(clean).toContain("没有阻断问题 · 2 条发现");
    expect(clean).toContain("展开报告");
    expect(clean).not.toContain("P2 app.ts:3"); // the report opens on a click
    expect(reviewed({ id: "rv_1", state: "blocking", count: 3, blocking: 1, findings: "P0 x" })).toContain("还剩 1 条阻断问题 · 3 条发现");
    expect(reviewed({ id: "rv_1", state: "running" })).toContain("进行中");
    expect(reviewed({ id: "rv_1", state: "failed" })).toContain("没评审完");
    expect(reviewed({ id: "rv_1", state: "cancelled" })).not.toContain("auto-review");
  });

});
