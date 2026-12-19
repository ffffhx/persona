// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => vi.fn());
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));

import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { getFeedState, type FeedItem } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";
import { reset } from "../../lib/store";
import { AssistantActionBar } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
if (typeof globalThis.ResizeObserver === "undefined") {
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
}
beforeAll(() => loadPages(), 60_000);

const conversation = "main-conv";
const at = "2026-12-19T08:00:00Z";
const label = {
  running: t("assistant-tasks.tray_running"),
  needs: t("assistant-tasks.tray_needs_you"),
  done: t("sidebar-task-results.done"),
};

let host: HTMLDivElement;
let root: Root;

const makeDraft = (overrides: Partial<FeedItem> = {}): FeedItem => ({
  id: "draft-lark-1",
  conversation,
  at,
  kind: "message",
  body: {
    source: "larkx",
    chat: "Release Group",
    chat_id: "oc_release_1",
    reply_to: "om_topic_9",
    tool: "larkx_send",
    note: "Please double-check the ETA before sending.",
    mentions: [{ id: "1001", name: "Alice" }, { id: "1002", name: "Bob" }],
    draft: "@Alice @Bob release build is ready.",
  },
  ...overrides,
});

const entries = () => [...host.querySelectorAll<HTMLButtonElement>("[data-assistant-actionbar] [data-tray-entry]")];
const entry = (key: string) => host.querySelector<HTMLButtonElement>(`[data-assistant-actionbar] [data-tray-entry="${key}"]`)!;
const openNeedsRows = () =>
  act(async () => {
    host.querySelectorAll<HTMLButtonElement>('button[data-needs-row][aria-expanded="false"]').forEach((b) => b.click());
  });
const buttonByText = (scope: ParentNode, text: string) =>
  [...scope.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === text);

beforeEach(() => {
  api.mockReset();
  toast.mockReset();
  reset();
  localStorage.clear();
  Object.assign(getFeedState(), { feeds: { [conversation]: [makeDraft()] }, plans: {}, taskCards: {}, routes: {}, busy: {}, later: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  localStorage.clear();
  delete getFeedState().feeds[conversation];
});

describe("outgoing drafts in the existing Needs you capsule", () => {
  it("counts pending outgoing drafts in Needs you (3 capsules only), shows target/@mentions, edits and sends", async () => {
    let resolveSend!: (v: unknown) => void;
    api.mockImplementationOnce(() => new Promise((resolve) => { resolveSend = resolve; }));

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
    });

    // Strictly 3 capsules (no 4th tab) and badge count includes the pending outgoing draft.
    expect(entries().map((b) => b.textContent)).toEqual([label.running, `${label.needs}1`, label.done]);

    await act(async () => entry("needs").click());
    const folded = host.querySelector<HTMLButtonElement>('button[data-needs-row="message:draft-lark-1"]')!;
    expect(folded.textContent).toContain("Release Group");
    expect(folded.textContent).toContain("@Alice @Bob");

    await openNeedsRows();
    await vi.waitFor(() => expect(host.querySelector('[data-testid="message-card"]')).not.toBeNull());
    const card = host.querySelector<HTMLElement>('[data-testid="message-card"]')!;
    expect(card.dataset.outgoingDraft).toBe("true");
    expect(card.textContent).toContain(t("assistant-task-actions.source_lark"));
    expect(card.textContent).toContain("Release Group");
    expect(card.querySelector('[data-testid="draft-reply-to"]')?.textContent).toBe(t("assistant-task-actions.reply_in_thread"));
    expect([...card.querySelectorAll('[data-testid="draft-mention"]')].map((el) => el.textContent)).toEqual(["@Alice", "@Bob"]);
    expect(card.querySelector('[data-testid="draft-note"]')?.textContent).toContain("ETA");

    // Outgoing draft offers Send and Discard (no Later), and nothing is sent before explicit click.
    const sendBtn = buttonByText(card, t("assistant-task-actions.send"))!;
    const discardBtn = buttonByText(card, t("assistant-task-actions.discard_draft"))!;
    expect(sendBtn).toBeDefined();
    expect(discardBtn).toBeDefined();
    expect(api).not.toHaveBeenCalled();

    // Edit text in textarea before clicking Send.
    const textarea = card.querySelector("textarea")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setter.call(textarea, "@Alice release build is verified.");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });

    // Click Send twice rapidly: anti-double-click guard ensures only 1 request and disables buttons while in flight.
    act(() => sendBtn.click());
    act(() => sendBtn.click());
    expect(api).toHaveBeenCalledTimes(1);
    expect(api.mock.calls[0][0]).toBe("/assistant/feed/draft-lark-1/send");
    expect(api.mock.calls[0][1]).toMatchObject({ method: "POST", json: { text: "@Alice release build is verified." } });
    expect(sendBtn.disabled).toBe(true);
    expect(discardBtn.disabled).toBe(true);

    // Resolve send: card disappears from Needs you and badge count drops to 0.
    const sentItem: FeedItem = {
      ...makeDraft(),
      body: { ...makeDraft().body, sent_at: "2026-12-19T08:01:00Z", sent: "@Alice release build is verified." },
    };
    await act(async () => {
      resolveSend({ item: sentItem, already: false });
      await Promise.resolve();
    });
    expect(host.querySelector('[data-testid="message-card"]')).toBeNull();
    expect(entries().map((b) => b.textContent)).toEqual([label.running, label.needs, label.done]);
    expect(toast).toHaveBeenCalledWith(t("assistant-task-actions.outgoing_sent_done"), "ok");
  });

  it("keeps the card and edited text on send failure, and supports Discard + Undo", async () => {
    api.mockRejectedValueOnce(new ApiError(502, "upstream timeout", {}));

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
    });
    await act(async () => entry("needs").click());
    await openNeedsRows();
    await vi.waitFor(() => expect(host.querySelector('[data-testid="message-card"]')).not.toBeNull());
    const card = host.querySelector<HTMLElement>('[data-testid="message-card"]')!;
    const textarea = card.querySelector("textarea")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setter.call(textarea, "@Alice tweaked copy");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });

    await act(async () => buttonByText(card, t("assistant-task-actions.send"))!.click());
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("upstream timeout"), "error");
    expect(entries().map((b) => b.textContent)).toEqual([label.running, `${label.needs}1`, label.done]);
    expect(card.querySelector("textarea")!.value).toBe("@Alice tweaked copy");

    // Discard removes it immediately and updates Needs you badge; Undo restores it.
    const dismissedItem: FeedItem = {
      ...makeDraft(),
      body: { ...makeDraft().body, dismissed_at: "2026-12-19T08:02:00Z", dismissal_id: "dec_1" },
    };
    api.mockResolvedValueOnce({ item: dismissedItem, dismissal_id: "dec_1" });
    await act(async () => buttonByText(card, t("assistant-task-actions.discard_draft"))!.click());
    expect(api.mock.calls[1][0]).toBe("/assistant/feed/draft-lark-1/dismiss");
    expect(host.querySelector('[data-testid="message-card"]')).toBeNull();
    expect(entries().map((b) => b.textContent)).toEqual([label.running, label.needs, label.done]);
    expect(toast).toHaveBeenLastCalledWith(t("assistant-task-actions.discarded_not_sent"), "ok", expect.objectContaining({ label: t("assistant-task-actions.undo_dismiss") }));

    const undo = toast.mock.calls.at(-1)![2];
    api.mockResolvedValueOnce({ item: makeDraft() });
    await act(async () => undo.run());
    expect(api.mock.calls[2][0]).toBe("/assistant/feed/draft-lark-1/undo-dismiss");
    expect(entries().map((b) => b.textContent)).toEqual([label.running, `${label.needs}1`, label.done]);
  });

  it("renders draft image thumbnails in Needs you, opens lightbox preview on click, and handles broken previews gracefully", async () => {
    const withImages = makeDraft({
      id: "draft-lark-img",
      body: {
        ...makeDraft().body,
        images: [
          { id: "img_1", path: "/cache/persona-draft-media/img_1.png", name: "ui-closeup.png", mime: "image/png", size: 24576, width: 640, height: 360 },
          { id: "img_2", path: "/cache/persona-draft-media/img_2.png", name: "second-shot.png", mime: "image/png", size: 1048576, width: 800, height: 600 },
        ],
        image: "/cache/persona-draft-media/img_1.png",
      },
    });
    getFeedState().feeds[conversation] = [withImages];

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
      await import("../chat/ImageViewer");
    });

    await act(async () => entry("needs").click());
    const folded = host.querySelector<HTMLButtonElement>('button[data-needs-row="message:draft-lark-img"]')!;
    expect(folded.textContent).toContain(t("assistant-task-actions.draft_images_badge", { count: 2 }));

    await openNeedsRows();
    await vi.waitFor(() => expect(host.querySelector('[data-testid="draft-images"]')).not.toBeNull());
    const thumbs = [...host.querySelectorAll<HTMLButtonElement>('[data-testid="draft-image-thumb"]')];
    expect(thumbs).toHaveLength(2);
    const imgs = thumbs.map((btn) => btn.querySelector("img")!);
    expect(imgs[0].getAttribute("src")).toContain("/api/v1/assistant/feed/draft-lark-img/media/0");
    expect(imgs[1].getAttribute("src")).toContain("/api/v1/assistant/feed/draft-lark-img/media/1");
    expect(host.textContent).toContain("ui-closeup.png");
    expect(host.textContent).toContain("640×360");

    // Clicking a thumbnail opens the lightbox viewer portal on document.body.
    await act(async () => thumbs[0].click());
    await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')).not.toBeNull());
    const dialogImg = document.querySelector<HTMLImageElement>('[role="dialog"] img')!;
    expect(dialogImg.getAttribute("src")).toContain("/api/v1/assistant/feed/draft-lark-img/media/0");

    // Close the lightbox cleanly via Escape.
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')).toBeNull());

    // Broken image triggers clear fallback state without crashing.
    await act(async () => {
      imgs[1].dispatchEvent(new Event("error"));
    });
    expect(host.querySelector('[data-testid="draft-image-broken"]')?.textContent).toContain(t("assistant-task-actions.draft_image_missing"));
  });
});
