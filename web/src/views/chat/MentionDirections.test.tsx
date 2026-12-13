// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { applyLeadersEvent, resetDirectionNames } from "../../lib/direction-names";
import { loadPages } from "../../lib/lazy-page";
import { addContext, getContexts, newContext, removeContext } from "../../lib/links";
import { resetManagerChoice } from "../../lib/manager-choice";
import { applyCompleteSessions, reset } from "../../lib/store";
import { parseUserText } from "../../lib/turns";
import type { Session } from "../../lib/types";
import { Composer, type Outgoing } from "./Composer";
import type { MentionSource } from "./ComposerPanel";

const row = (session_id: string, title: string, rest: Partial<Session> = {}): Session => ({
  machine_id: "example-hub",
  session_id,
  title,
  cwd: "",
  assistant: true,
  status: "idle",
  ...rest,
});

const MAIN = row("main", "Assistant");
const BG_SUPERVISOR = row("bg-sup", "Background supervisor");
const RELEASE = row("release-direction", "Release planning", {
  last_text: "The preview is ready.",
});
const REVIEW = row("review-direction", "Review planning");
const TRIP = row("trip", "Weekend trip");
const AGENT = row("agent", "Weather app", { assistant: false, agent: "claude" });
const ARCHIVED = row("archived", "Archived direction", { archived: true });
const RELEASE_NAME = "Release Review";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeAll(async () => {
  await loadPages();
  await initI18n("en");
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  for (const key of ["example-hub/main", "example-hub/release-direction", "example-hub/other-agent"]) {
    for (const ref of getContexts(key)) removeContext(key, ref.id);
  }
  resetDirectionNames();
  resetManagerChoice();
  reset();
});

beforeEach(() => {
  Element.prototype.scrollIntoView ??= () => {};
  localStorage.clear();
  reset();
  resetDirectionNames();
  resetManagerChoice();
  applyCompleteSessions([MAIN, BG_SUPERVISOR, RELEASE, REVIEW, TRIP, AGENT], [], {
    assistant: {
      machine_id: "example-hub",
      main: MAIN.session_id,
      background_supervisor: BG_SUPERVISOR.session_id,
      leaders: [MAIN.session_id, BG_SUPERVISOR.session_id, RELEASE.session_id, REVIEW.session_id, ARCHIVED.session_id],
      conversations: [MAIN, BG_SUPERVISOR, RELEASE, REVIEW, TRIP, ARCHIVED],
    },
  });
  applyLeadersEvent([{ id: RELEASE.session_id, name: RELEASE_NAME }]);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

const render = (
  source: Partial<MentionSource> = {},
  onSend: (out: Outgoing) => Promise<boolean> = async () => true,
  draftKey = source.self ?? "example-hub/main",
) => {
  const mention: MentionSource = {
    self: draftKey,
    files: () => [],
    directions: true,
    ...source,
  };
  act(() => root.render(<Composer draftKey={draftKey} placeholder="" mention={mention} onSend={onSend} />));
};

const box = () => host.querySelector("textarea")!;
const headings = () => [...host.querySelectorAll("[data-composer-panel-heading]")].map((h) => h.textContent);
const options = () => [...host.querySelectorAll<HTMLButtonElement>('[role="option"]:not([data-panel-action])')];

async function type(text: string) {
  const el = box();
  await act(async () => {
    el.focus();
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, text);
    el.setSelectionRange(text.length, text.length);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    await vi.dynamicImportSettled();
  });
}

const choose = (key: string) => act(() => void box().dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })));

describe("@ directions in the Assistant composer", () => {
  it("lists unarchived directions in leader order, excluding main, background supervisor, archived, and current chat", async () => {
    render();
    await type("@");
    expect(headings()).toEqual(["Directions"]);
    const texts = options().map((o) => o.textContent ?? "");
    expect(texts[0]).toContain(RELEASE_NAME);
    expect(texts[1]).toContain("Review planning");
    expect(texts.some((t) => t.includes("Assistant"))).toBe(false);
    expect(texts.some((t) => t.includes("Background supervisor"))).toBe(false);
    expect(texts.some((t) => t.includes("Archived direction"))).toBe(false);
    expect(texts.some((t) => t.includes("Weekend trip"))).toBe(false);
  });

  it("excludes the current direction chat and supports searching by cached name or opaque ID", async () => {
    render({ self: "example-hub/release-direction" });
    await type("@review-direction");
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining("Review planning")]);
    await type("@release");
    expect(options().some((o) => o.textContent?.includes(RELEASE_NAME))).toBe(false);
  });

  it.each([
    { label: "an Agent chat", source: { directions: undefined, self: "example-hub/other-agent" } },
    { label: "another manager's chat", source: { directions: "other-assistant" } },
  ])("keeps direction rows out of $label", async ({ source }) => {
    render(source);
    await type("@");
    expect(headings()).not.toContain("Directions");
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining("Weather app")]);
  });

  it("picks a direction from the + panel and sends a leading persona-context block with excerpt", async () => {
    const sendHere = vi.fn(async (_out: Outgoing) => true);
    render({}, sendHere);
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-composer-plus]")!.click();
      await vi.dynamicImportSettled();
    });
    expect(headings()).toContain("Directions");
    const search = host.querySelector<HTMLInputElement>("[data-composer-panel-search]")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, RELEASE_NAME);
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining(RELEASE_NAME)]);
    await act(async () => {
      options()[0].click();
      await vi.dynamicImportSettled();
    });
    expect(host.querySelector('[data-composer-panel="plus"]')).toBeNull();

    await type("Please summarize progress.");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('button[aria-label="Send"]')!.click();
    });
    expect(sendHere).toHaveBeenCalledOnce();
    const sent = sendHere.mock.calls[0][0];
    expect(sent.text).toMatch(/^<persona-context kind="context" title="Release Review" url="persona:\/\/session\/example-hub\/release-direction"/);
    const parsed = parseUserText(sent.text);
    expect(parsed.text).toBe("Please summarize progress.");
    expect(parsed.contexts).toEqual([{
      kind: "context",
      title: RELEASE_NAME,
      url: "persona://session/example-hub/release-direction",
      attrs: {
        direction_id: RELEASE.session_id,
        session_id: RELEASE.session_id,
        machine_id: RELEASE.machine_id,
        conversation_id: RELEASE.session_id,
      },
      text: expect.stringContaining("The preview is ready."),
    }]);
  });

  it("picks with @ keyboard Enter and keeps a direction distinct from a plain session ref with the same URL", async () => {
    const sendHere = vi.fn(async (_out: Outgoing) => true);
    render({}, sendHere);
    await type("@release");
    choose("Enter");
    expect(box().value).toBe("");
    // Also add a plain session context pointing at the same URL (e.g., an external linked session): must stay distinct.
    act(() => {
      addContext("example-hub/main", newContext("context", "Linked Session", "persona://session/example-hub/release-direction", "Session body"));
    });
    expect(getContexts("example-hub/main")).toHaveLength(2);
    await type("Compare both.");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('button[aria-label="Send"]')!.click();
    });
    expect(sendHere).toHaveBeenCalledOnce();
    const parsed = parseUserText(sendHere.mock.calls[0][0].text);
    expect(parsed.contexts.map((c) => [c.title, c.attrs?.direction_id])).toEqual([
      [RELEASE_NAME, RELEASE.session_id],
      ["Linked Session", undefined],
    ]);
  });
});
