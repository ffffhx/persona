// @vitest-environment jsdom
import { beforeEach, expect, it, vi } from "vitest";
import { getState, refreshTodos } from "./store";
import { api } from "./api";
import { observeResult, readResult, retryResultReads } from "./task-result-read";
import { classifyTask, type TaskFacts } from "./sidebar-task-groups";
import type { Todo } from "./todos";

let task: Todo;
const write = vi.hoisted(() => vi.fn());
vi.mock("./api", async importOriginal => ({ ...await importOriginal<typeof import("./api")>(), api: write }));

beforeEach(() => {
  localStorage.clear();
  task = { id: "X", manager: "M", title: "X", created_at: "", updated_at: "", task_results: [{ id: "A", text: "answer A" }] };
  getState().todos = [task];
  write.mockReset();
});

it("retries the displayed ID after failure and preserves a sibling published in flight", async () => {
  write.mockRejectedValueOnce(new Error("offline"));
  readResult(task, "A");
  await vi.waitFor(() => expect(write).toHaveBeenCalledTimes(1));
  expect(task.task_results![0].seen).toBeFalsy();
  task = { ...task, task_results: [...task.task_results!, { id: "B", text: "answer B" }] };
  getState().todos = [task];
  write.mockResolvedValueOnce({ result_id: "A" });
  retryResultReads();
  await vi.waitFor(() => expect(getState().todos[0].task_results![0].seen).toBe(true));
  expect(task.task_results![1].seen).toBeFalsy();
  expect(write.mock.calls.map(([path]) => path)).toEqual(["/todos/X/results/A/seen", "/todos/X/results/A/seen"]);
  expect(localStorage.length).toBe(0);
});

it("retires a lost response when a refresh confirms exactly that receipt", async () => {
  vi.mocked(api).mockRejectedValueOnce(new Error("lost response"));
  readResult(task, "A");
  await vi.waitFor(() => expect(write).toHaveBeenCalledTimes(1));
  task.task_results![0].seen = true;
  retryResultReads();
  expect(write).toHaveBeenCalledTimes(1);
  expect(localStorage.length).toBe(0);
});

it("requires a connected, visible result in the foreground", () => {
  let update!: (entries: object[]) => void;
  vi.stubGlobal("IntersectionObserver", class {
    constructor(cb: typeof update) { update = cb; }
    observe() {} disconnect() {}
  });
  const el = document.createElement("p");
  document.body.appendChild(el);
  const ack = vi.fn();
  const stop = observeResult(el, ack);
  update([{ isIntersecting: false, intersectionRect: { height: 0 } }]);
  el.hidden = true;
  update([{ isIntersecting: true, intersectionRect: { height: 12, width: 20 } }]);
  expect(ack).not.toHaveBeenCalled();
  el.hidden = false;
  update([{ isIntersecting: true, intersectionRect: { height: 12, width: 20 } }]);
  expect(ack).toHaveBeenCalledTimes(1);
  stop?.();
  el.remove();
  vi.unstubAllGlobals();
});

it("covers 192 mutually exclusive placements and reaches all rules", () => {
  const hits = new Map<string, number>();
  for (const l of ["archive","open","final"] as const)
    for (const u of ["unread","unresolved","seen","none"] as const)
      for (let bits = 0; bits < 16; ++bits) {
        const f: TaskFacts = { l, u, q: !!(bits & 1), w: !!(bits & 2), h: !!(bits & 4), n: !!(bits & 8) };
        const { rule, group } = classifyTask(f);
        expect(["needs","running","done","hidden"]).toContain(group);
        hits.set(rule, (hits.get(rule) || 0) + 1);
      }
  expect(Object.fromEntries([...hits].sort())).toEqual({ R01:96, R02:32, R03:4, R04:12, R05:8, R06:4, R07:9, R08:9, R09:9, R10:9 });
  expect(classifyTask({ l: "open", q: false, w: false, p: true, h: true, n: true, u: "unread" })).toEqual({ group: "hidden", rule: "R05p" });
  expect(classifyTask({ l: "open", q: true, w: true, p: true, h: true, n: true, u: "unread" })).toEqual({ group: "hidden", rule: "R05p" });
});

it("R2-9 applies the pending GET publishing B after the real PUT for A commits", async () => {
  const before = task;
  let finish!: (page: unknown) => void;
  write.mockImplementation(async (path: string) => path === "/todos"
    ? new Promise(resolve => { finish = resolve; }) : {result_id:"A"});
  const pending = refreshTodos();
  readResult(task, "A");
  await vi.waitFor(() => expect(write).toHaveBeenCalledTimes(2));
  await Promise.resolve();
  const seenBeforeList = getState().todos[0].task_results![0].seen;
  finish({todos:[{...before,task_results:[...before.task_results!,{id:"B",text:"answer B"}]}],complete_managers:["M"]});
  await pending;
  await vi.waitFor(() => expect(getState().todos[0].task_results![0].seen).toBe(true));
  const results = getState().todos[0].task_results!;
  expect(results.map(r=>[r.id,!!r.seen])).toEqual([["A",true],["B",false]]);
  expect(seenBeforeList).toBeFalsy();
  expect(classifyTask({l:"open",q:false,w:false,h:false,n:false,u:results.some(r=>!r.seen) ? "unread" : "seen"}).rule).toBe("R07");
});
