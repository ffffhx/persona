// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { getState } from "../lib/store";
import { LinkManager, stampedHeaders } from "../lib/manager-choice";
import type { Todo } from "../lib/todos";
import { TodoAskLine, TodoAskPanel } from "./TodoAsk";
import TaskResultReads from "./assistant/TaskResultReads";
import { Answer } from "./chat/SegmentView";

const api = vi.hoisted(() => vi.fn());
vi.mock("../lib/api", async original => ({ ...await original<typeof import("../lib/api")>(), api }));
const at = "2026-11-28T12:00:00Z";
const base: Todo = {id:"X", manager:"A", title:"Only a task title", created_at:at, updated_at:at};
let root: Root, host: HTMLElement;
const original = getState().todos;
const observations = new Map<Element,(entries: object[])=>void>();
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("matchMedia", () => ({ matches:false, addEventListener(){}, removeEventListener(){} }));
  vi.stubGlobal("IntersectionObserver",class {
    constructor(readonly cb:(entries:object[])=>void){}
    observe(el:Element){ observations.set(el,this.cb); }
    disconnect(){ for(const [el,cb] of observations) if(cb===this.cb) observations.delete(el); }
  });
  host=document.createElement("div");document.body.append(host);root=createRoot(host);
  api.mockReset().mockImplementation(async (path:string) => ({result_id:path.split("/").at(-2)}));
});
afterEach(() => {
  act(()=>root.unmount());host.remove();getState().todos=original;
  observations.clear();vi.unstubAllGlobals();
});
async function show(el:Element) {
  await vi.waitFor(()=>expect(observations.has(el)).toBe(true));
  await act(async()=>observations.get(el)!([{isIntersecting:true,intersectionRect:{height:12,width:80}}]));
}
it("P1-7 never turns a historical title-only close into a visible receipt target",async()=>{
  const todo={...base,task_results:[{id:"empty",text:"",legacy:true}]};
  getState().todos=[todo];
  await act(async()=>root.render(<TaskResultReads todo={todo}/>));
  expect(host.querySelector("details")).toBeNull();
  expect(observations.size).toBe(0);expect(api).not.toHaveBeenCalled();
});
it.each([TodoAskLine,TodoAskPanel])("P1-7 acknowledges only the displayed ask.done round",async View=>{
  const todo:Todo={...base,ask:{outcome:"done",asked_at:at,verdict:"Verified conclusion"},task_results:[
    {id:"older",text:"Verified conclusion",ask_round:"yesterday"},
    {id:"current",text:"Verified conclusion",ask_round:at},{id:"sibling",text:"another result"}]};
  getState().todos=[todo];
  await act(async()=>root.render(<View todo={todo}/>));
  const line=[...host.querySelectorAll("span")].find(el=>el.childElementCount===0&&el.textContent==="Verified conclusion")!;
  expect(api).not.toHaveBeenCalled();
  await show(line);
  expect(api.mock.calls.map(c=>c[0])).toEqual(["/todos/X/results/current/seen"]);
});
it("P1-7 keeps the receipt pending when the verdict displays only a substitute", async () => {
  const todo: Todo = {...base, ask:{outcome:"done", asked_at:at, verdict:"Deployed"},
    task_results:[{id:"current", ask_round:at, text:"Full delivery conclusion"}]};
  getState().todos = [todo];
  await act(async () => root.render(<TodoAskLine todo={todo}/>));
  expect(host.textContent).toContain("Deployed");
  expect(observations.size).toBe(0);
  expect(api).not.toHaveBeenCalled();
});
it("P1-8 confirms the displayed manager when task, machine, session and item all collide",async()=>{
  getState().todos=["A","B"].map(manager=>({...base,manager,task_results:[{id:"result-"+manager,text:"Answer",machine_id:"m",session_id:"s",item_id:"i"}]}));
  await act(async()=>root.render(<LinkManager.Provider value="B"><Answer bar mid="m" sid="s" item={{id:"i",role:"assistant",seq:1,kind:"text",text:"Answer"}}/></LinkManager.Provider>));
  await show(host.querySelector("[data-answer]")!);
  expect(api.mock.calls.filter(c=>c[0].endsWith("/seen"))).toEqual([["/todos/X/results/result-B/seen",{method:"PUT",headers:stampedHeaders("B")}]]);
  expect(getState().todos.map(t=>!!t.task_results![0].seen)).toEqual([false,true]);
});

it("R2-4 observes the conclusion body, not its visible prefix or a zero-width intersection", async () => {
  const text = "the actual report";
  const todo: Todo = {...base, ask:{outcome:"done",asked_at:at,verdict:"Completed: "+text},
    task_results:[{id:"current",text,ask_round:at}]};
  getState().todos = [todo];
  await act(async () => root.render(<TodoAskLine todo={todo}/>));
  const clipped = host.querySelector("[title]")!;
  await vi.waitFor(() => expect(observations.size).toBe(1));
  await act(async () => {
    for (const [target, notify] of observations) {
      const width = target === clipped ? 32 : 0; // The parent shows only the prefix.
      notify([{target, isIntersecting:true, intersectionRect:{height:12,width}}]);
    }
  });
  expect(api.mock.calls.map(call => call[0])).toEqual([]);
  const body = clipped.querySelector("span")!;
  expect(body.textContent).toBe(text);
  await show(body);
  expect(api.mock.calls.map(c=>c[0])).toEqual(["/todos/X/results/current/seen"]);
});
