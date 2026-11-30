// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { recordSidebarSizeAdjustment } from "./sidebar-scroll-anchor";
import { Sidebar } from "./Sidebar";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root, drawer: HTMLDivElement, list: HTMLElement, body: HTMLElement;
let frames: Map<number, FrameRequestCallback>;
let extent: number, growth: number, resized: () => void;
const render = (name: "home" | "terminal") => act(() => root.render(<Sidebar route={{ name }} onSearch={() => {}} onNewAgent={() => {}} />));

async function frame() {
  // Deliver mutations, then the callbacks for the next paint, in browser order.
  await act(async () => {
    await Promise.resolve();
    const batch = [...frames.values()];
    frames.clear();
    batch.forEach(cb => cb(16));
  });
}
function scroll(top: number) {
  list.scrollTop = top;
  list.dispatchEvent(new Event("scroll"));
}
const rect = (top: number, height: number) => new DOMRect(0, top, 200, height);

beforeEach(async () => {
  frames = new Map();
  vi.stubGlobal("ResizeObserver", class {
    constructor(private readonly callback: () => void) {}
    observe(el: Element) { if (el.hasAttribute("data-sidebar-rows")) resized = this.callback; }
    unobserve() {}
    disconnect() {}
  });
  let id = 0;
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => { frames.set(++id, cb); return id; });
  vi.stubGlobal("cancelAnimationFrame", (key: number) => frames.delete(key));
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}")));
  drawer = document.createElement("div");
  drawer.setAttribute("data-sidebar-column", "");
  document.body.append(drawer);
  root = createRoot(drawer);
  render("home");
  list = drawer.querySelector("[data-sidebar-rows]")!;
  list.style.overflowY = "auto";
  extent = 1700;
  growth = 0;
  Object.defineProperties(list, { clientHeight: { configurable: true, value: 400 }, scrollHeight: { get: () => extent } });
  list.getBoundingClientRect = () => rect(0, 400);
  body = document.createElement("section");
  list.append(body);
  for (let i = 0; i < 17; i++) {
    const row = document.createElement("a");
    row.href = `/s/demo/agent-${i}`;
    body.append(row);
  }
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    if (body.contains(this)) return rect([...body.children].indexOf(this) * 100 + growth - list.scrollTop, 100);
    if (this.matches('a[href="/terminal"]')) return rect(1400 - list.scrollTop, 30);
    return rect(0, 0);
  });
  Object.defineProperty(document, "elementFromPoint", { configurable: true, value: (_x: number, y: number) => body.children[Math.floor((list.scrollTop + y - growth) / 100)] });
  vi.spyOn(HTMLElement.prototype, "getClientRects").mockImplementation(function (this: HTMLElement) {
    return [this.getBoundingClientRect()] as unknown as DOMRectList;
  });
  scroll(615);
  await frame();
});

afterEach(() => {
  act(() => root.unmount());
  drawer.remove();
  Reflect.deleteProperty(document, "elementFromPoint");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it.each(["append", "resize"])("keeps the previous bottom after a last-row %s", async (kind) => {
  scroll(1300);
  await frame();
  extent += 40;
  if (kind === "append") body.append(document.createElement("div"));
  else resized();
  await frame();
  expect(list.scrollHeight - list.clientHeight - list.scrollTop).toBe(0);
});

it.each(["above", "below"])("lets the reader leave the bottom while a row grows %s", async (where) => {
  scroll(1300);
  await frame();
  list.dispatchEvent(new WheelEvent("wheel", { deltaY: -40 }));
  scroll(1260);
  extent += 40;
  if (where === "above") growth += 40;
  resized();
  await frame();
  expect(list.scrollTop).toBe(where === "above" ? 1300 : 1260);
});

it.each(["fold", "drawer"])("retains navigation through a %s layout scroll", async (kind) => {
  const target = list.querySelector<HTMLElement>('a[href="/terminal"]')!;
  Object.defineProperty(target, "offsetHeight", { value: 30 });
  const gate = kind === "fold" ? target.parentElement! : drawer;
  const attr = kind === "fold" ? "data-sidebar-fold-moving" : "inert";
  gate.setAttribute(attr, "");
  render("terminal");
  const adjusted = kind === "fold" ? 220 : 140;
  scroll(adjusted);
  await frame();
  expect(list.scrollTop).toBe(adjusted);
  gate.removeAttribute(attr);
  await frame();
  expect(list.scrollTop).toBe(1215);
});

it("lets user input cancel a pending reveal", async () => {
  const target = list.querySelector<HTMLElement>('a[href="/terminal"]')!;
  Object.defineProperty(target, "offsetHeight", { value: 30 });
  drawer.setAttribute("inert", "");
  render("terminal");
  drawer.removeAttribute("inert");
  list.dispatchEvent(new WheelEvent("wheel", { deltaY: -40 }));
  scroll(575);
  await frame();
  expect(list.scrollTop).toBe(575);
});

it.each([-40, 40])("preserves a wheel step of %i and an insertion in the same frame", async (delta) => {
  list.dispatchEvent(new WheelEvent("wheel", { deltaY: delta }));
  growth += 40;
  extent += 40;
  body.before(document.createElement("div"));
  scroll(615 + delta);
  await frame();
  expect(list.scrollTop).toBe(615 + delta + 40);
});

it.each([20, 60])("completes an automatic correction of %i without double counting", async (adjusted) => {
  growth += 60;
  scroll(615 + adjusted);
  await frame();
  expect(list.scrollTop).toBe(675);
});

it("composes a user step, a virtualizer write and the remaining growth", async () => {
  list.dispatchEvent(new WheelEvent("wheel", { deltaY: -40 }));
  scroll(575);
  growth += 60;
  recordSidebarSizeAdjustment(list, 20);
  scroll(595);
  await frame();
  expect(list.scrollTop).toBe(635);
});

it("reacquires visible agents by identity after their tree remounts", async () => {
  growth += 40;
  const tree = body.cloneNode(true) as HTMLElement;
  body.replaceWith(tree);
  body = tree;
  await frame();
  expect(list.scrollTop).toBe(655);
});

/** A 160px viewport over 80 tree rows. The gap belongs to the containing group.
 * Inserting a block moves only the rows at or after its content coordinate. */
async function treeViewport(top: number) {
  scroll(0);
  await frame();
  Object.defineProperty(list, "clientHeight", { value: 160 });
  list.getBoundingClientRect = () => rect(0, 160);
  extent = 1600;
  let insertion = Infinity;
  body.replaceChildren();
  for (let i = 0; i < 80; i++) {
    const row = document.createElement("a");
    row.href = `/s/tree/${i}`;
    row.getBoundingClientRect = () => rect(i * 20 + (i * 20 >= insertion ? growth : 0) - list.scrollTop, 19);
    body.append(row);
  }
  Object.defineProperty(document, "elementFromPoint", { configurable: true, value: (_x: number, y: number) =>
    [...body.children].find(row => {
      const r = row.getBoundingClientRect();
      return r.top <= y && y < r.bottom;
    }) ?? body });
  scroll(top);
  await frame();
  return (at: number, pixels: number) => {
    insertion = at;
    extent += pixels;
    growth = pixels;
    resized();
  };
}

it.each([[820, 640], [600, 700]])("PageUp keeps the new page when 60px is inserted at %i", async (at, expected) => {
  const insert = await treeViewport(800);
  body.children[42].dispatchEvent(new KeyboardEvent("keydown", { key: "PageUp", bubbles: true }));
  scroll(640);
  insert(at, 60);
  await frame();
  expect(list.scrollTop).toBe(expected);
});

it.each([[940, 1020], [1160, 960]])("PageDown keeps the new page when 60px is inserted at %i", async (at, expected) => {
  const insert = await treeViewport(800);
  body.children[42].dispatchEvent(new KeyboardEvent("keydown", { key: "PageDown", bubbles: true }));
  scroll(960);
  insert(at, 60);
  await frame();
  expect(list.scrollTop).toBe(expected);
});

it("leaves a reader who stopped one pixel short of the bottom in place", async () => {
  const insert = await treeViewport(1439);
  insert(1600, 75);
  await frame();
  expect(list.scrollTop).toBe(1439);
});

it("keeps a one-pixel upward step while 75px is appended", async () => {
  const insert = await treeViewport(1440);
  list.dispatchEvent(new WheelEvent("wheel", { deltaY: -1 }));
  scroll(1439);
  insert(1600, 75);
  await frame();
  expect(list.scrollTop).toBe(1439);
});

it("remembers a subpixel departure after scrollend until the reader returns", async () => {
  const insert = await treeViewport(1440);
  list.dispatchEvent(new WheelEvent("wheel", { deltaY: -0.5 }));
  scroll(1439.5);
  list.dispatchEvent(new Event("scrollend"));
  await frame();
  insert(1600, 75);
  await frame();
  expect(list.scrollTop).toBe(1439.5);
  scroll(1515);
  await frame();
  insert(1675, 20);
  await frame();
  expect(list.scrollTop).toBe(1535);
});

it("keeps four one-pixel upward steps across frames", async () => {
  await treeViewport(1440);
  for (let n = 0; n < 4; n++) {
    list.dispatchEvent(new WheelEvent("wheel", { deltaY: -1 }));
    scroll(list.scrollTop - 1);
    await frame();
  }
  expect(list.scrollTop).toBe(1436);
});

it("anchors tree rows when all three hit tests land in gaps", async () => {
  const insert = await treeViewport(419);
  for (const y of [40, 80, 120]) expect(document.elementFromPoint(100, y)).toBe(body);
  insert(200, 60);
  await frame();
  expect(list.scrollTop).toBe(479);
});

it.each([["Shift", 1130], ["PageUp", 420]] as const)("handles %s while the navigation target unfolds", async (key, expected) => {
  const target = list.querySelector<HTMLElement>('a[href="/terminal"]')!;
  Object.defineProperty(target, "offsetHeight", { value: 30 });
  target.getBoundingClientRect = () => rect(1315 - list.scrollTop, 30);
  const gate = target.parentElement!;
  gate.setAttribute("data-sidebar-fold-moving", "");
  render("terminal");
  scroll(420);
  await frame();
  const sibling = body.firstElementChild as HTMLElement;
  sibling.focus();
  sibling.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
  gate.removeAttribute("data-sidebar-fold-moving");
  await frame();
  expect(list.scrollTop).toBe(expected);
});
