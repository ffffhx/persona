import { expect, it } from "vitest";
import { sidebarTaskRows } from "./sidebar-task-groups";
import { mergeTodoSnapshot } from "./store";
import type { PlanTask, TaskPlan } from "./feed";
import type { Todo } from "./todos";
import type { Session } from "./types";

const old = "2026-11-27T12:00:00Z";
const now = "2026-11-28T12:00:00Z";
const base: Todo = { id: "X", title: "task", manager: "M", created_at: old, updated_at: now };
function placement(patch: Partial<Todo>, sessions: Partial<Session>[] = [], slot?: Partial<PlanTask>, others: Todo[] = []) {
  const agents = sessions.map((s,i) => ({ machine_id: "M", session_id: String(i), state: "idle", ...s }) as Session);
  const todo = { ...base, agents: agents.map(s => ({machine_id: "M", session_id: s.session_id, linked_at: old})), ...patch };
  const plan = { id: "P", state: "started", conversation: "main", updated_at: now, tasks: [{ todo_id: "X", ...slot }] } as TaskPlan;
  return sidebarTaskRows({ conversation: "main", main: "main", manager: "M", todos: [todo,...others], sessions: agents,
    cards: [], interactions: [], feed: [], plans: slot ? {P: plan} : {}, now: Date.parse(now) }).rows.find(r => r.todo.id === "X")!;
}

it("P1-1 requires explicit takeover, including for completed siblings with identical titles", () => {
  const failed = {plan_id:"P", done_at:now, start_error:"failed"};
  const sibling = {...base,id:"Y",plan_id:"P",done_at:now,done_by:"auto"};
  expect(placement(failed,[],undefined,[sibling]).rule).toBe("R01");
  expect(placement(failed,[],undefined,[{...sibling,lineage:[{todo_id:"Y",continues:"X",started:now}]}]).rule).toBe("R02");
});

it("P1-2 distinguishes a slot failure from an active remedy for the same slot", () => {
  const todo = {plan_id:"P", task_results:[{id:"A1",text:"prior output"}]};
  expect(placement(todo,[],{error:"shell unavailable"}).rule).toBe("R01");
  expect(placement(todo,[],{start:{state:"failed",at:now}}).rule).toBe("R01");
  expect(placement(todo,[],{error:"shell unavailable",start:{state:"remedying",at:now}})).toMatchObject({rule:"R06",reason:"remedying"});
});

it("P1-3 dates owner waits and pending reviews independently of earlier verdicts", () => {
  const sup = { supervisor:"main",reviews:[{at:old,verdict:"accepted" as const}],updated_at:now };
  expect(placement({reopened_at:now,supervision:{...sup,waits:{at:now}}}).rule).toBe("R01");
  expect(placement({reopened_at:now,supervision:{...sup,state:"pending_review",pending_since:now}}).rule).toBe("R05");
  expect(placement({reopened_at:now,supervision:{...sup,state:"accepted"}}).rule).toBe("R10");
});

it("P1-4 counts a running background command while the foreground waits externally", () => {
  const s = {work:{phase:"blocked",on:"external"}, background_working:true} as Partial<Session>;
  expect(placement({},[s]).rule).toBe("R04");
  expect(placement({task_results:[{id:"A",text:"finished A"}]},[s]).rule).toBe("R03");
  expect(placement({},[{...s,background_waiting:true}]).rule).toBe("R06");
});

it("P1-5 keeps a delivered legacy answer unresolved with empty upgraded ledger", () => {
  const s = {state:"unread",last_text:"original final answer"} as Partial<Session>;
  expect(placement({task_results:[],seen_at:now},[s])).toMatchObject({rule:"R08",reason:"legacy"});
  expect(placement({task_results:[],reopened_at:now},[s]).rule).toBe("R10");
});

it("P1-6 moves a reported concern back to unread on a second formal report", () => {
  const done = {kind:"concern", done_at:now, done_by:"reported"} as const;
  const first = {id:"first-decision", text:"report one", seen:true};
  expect(placement({...done,task_results:[first]}).rule).toBe("R09");
  expect(placement({...done,task_results:[first,{id:"second-decision",text:"report two"}]}).rule).toBe("R07");
});

it("P1-9 retains missing pages and deletes rows only for explicitly complete managers", () => {
  const other = {...base,manager:"Z"};
  expect(mergeTodoSnapshot([base,other],{todos:[]},"M")).toEqual([base,other]);
  expect(mergeTodoSnapshot([base,other],{todos:[], complete_managers:["M"]},"M")).toEqual([other]);
  expect(mergeTodoSnapshot([base,other],{todos:[{...base,title:"changed"}]},"M")).toEqual([{...base,title:"changed"},other]);
});

it("P2-a labels unknown and future raw enums while independent evidence still wins", () => {
  for (const s of [{state:"future"}, {state:undefined,status:"future"}, {state:"unknown"}]) {
    expect(placement({},[s as Partial<Session>])).toMatchObject({rule:"R10",reason:"unknown"});
  }
  expect(placement({},[{state:"future",starting:true} as unknown as Session]).rule).toBe("R04");
});

it("R2-2 ignores a sibling plan update when dating a failed slot", () => {
  const past = "2026-11-25T12:00:00Z";
  const t = {plan_id:"P", created_at:past, updated_at:past};
  expect(placement(t, [], {error:"failed 72 hours ago"}).rule).toBe("R10");
  expect(placement(t, [], {start:{state:"failed",at:now}}).rule).toBe("R01");
});

it("R2-3 keeps an unchanged delivered answer after release without restoring active ownership", () => {
  const s = {state:"unread", last_text:"final report", work:{phase:"done",turn_at:old}} as Partial<Session>;
  const link = {machine_id:"M",session_id:"0",linked_at:old};
  for (const agent of [link, {...link,released_at:now}]) {
    expect(placement({agents:[agent],task_results:[]},[s])).toMatchObject({rule:"R08",reason:"legacy"});
  }
  expect(placement({agents:[{...link,released_at:old}],task_results:[]},[{...s,work:{phase:"done",turn_at:now}}]).rule).toBe("R10");
});

it("R2-8 preserves omitted result evidence only for a partial snapshot of the same task round", () => {
  const prior = {...base, reopened_at:old, task_results:[{id:"A",text:"answer"}]};
  const renamed = {...base,title:"new title"};
  expect(mergeTodoSnapshot([prior], {todos:[renamed]}, "M")[0]).toMatchObject({...prior,title:"new title"});
  expect(mergeTodoSnapshot([prior], {todos:[{...renamed,reopened_at:now}]}, "M")[0].task_results).toBeUndefined();
  expect(mergeTodoSnapshot([prior], {todos:[renamed],complete_managers:["M"]}, "M")[0].task_results).toBeUndefined();
});

it("folds only the historical conclusion round, preserving independent results and decisions", () => {
  const history = { done_at: now, done_by: "review", conclusion_hidden_round: old };
  const notice = { id: "old", ask_round: old, text: "Completed work" };
  expect(placement(history).group).toBe("hidden");
  expect(placement({ ...history, task_results: [notice] }).group).toBe("hidden");
  expect(placement({ ...history, task_results: [notice, { id: "other", text: "Separate result" }] }).rule).toBe("R07");
  expect(placement({ ...history, task_results: [{ ...notice, ask_round: now }] }).rule).toBe("R07");
  expect(placement({ ...history, done_at: null, supervision: { state: "needs_user", supervisor: "main", updated_at: now } }).group).toBe("needs");
});

it("moves open orphaned or stopped-incomplete tasks out of In progress into Needs you while preserving active waits", () => {
  const closed = { state: "offline", status: "offline" } as Partial<Session>;
  const orphaned = { reason: "closed" as const, since: old };
  // Orphaned open tasks with closed/offline agents belong in Needs you, never In progress.
  expect(placement({ orphaned }, [closed])).toMatchObject({ group: "needs", rule: "R01" });
  expect(placement({ orphaned, check: { verdict: "waiting", reason: "No judge", at: now } }, [closed])).toMatchObject({ group: "needs", rule: "R01" });
  expect(placement({ orphaned, supervision: { supervisor: "main", state: "rework", updated_at: now } }, [closed])).toMatchObject({ group: "needs", rule: "R01" });
  // Even before orphaned arrives, a stopped/offline agent with an incomplete check or open concern moves to Needs you.
  expect(placement({ check: { verdict: "not_done", at: now } }, [closed])).toMatchObject({ group: "needs", rule: "R01" });
  expect(placement({ kind: "concern" }, [closed])).toMatchObject({ group: "needs", rule: "R01" });
  // An offline session with stale work.phase=blocked is not actively waiting in In progress.
  expect(placement({}, [{ ...closed, work: { phase: "blocked", on: "external" } }])).toMatchObject({ group: "hidden", rule: "R10" });
  // Guardrails: live running sibling, active PR review wait, parked task, or delivered unread task keep their own buckets.
  expect(placement({ orphaned }, [closed, { state: "working", status: "working" }])).toMatchObject({ group: "running", rule: "R04" });
  const pr = "https://github.com/example/app/pull/9";
  expect(placement({ orphaned, pr_url: pr, pr_status: { url: pr, state: "open", draft: false, review: "required", checks: "success", conflicts: false, checked_at: now } }, [closed])).toMatchObject({ group: "running", rule: "R05" });
  expect(placement({ orphaned, supervision: { supervisor: "main", state: "parked", parked: { reason: "Wait", until: now, waiting_on: "date", count: 1 }, updated_at: now } }, [closed])).toMatchObject({ group: "hidden", rule: "R05p" });
  expect(placement({ orphaned, check: { verdict: "done", at: now }, task_results: [{ id: "r1", text: "Done" }] }, [closed])).toMatchObject({ group: "done", rule: "R07" });
});
