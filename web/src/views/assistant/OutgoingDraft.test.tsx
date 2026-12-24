// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => vi.fn());
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("../../lib/url-sign", async (orig) => ({
  ...(await orig<typeof import("../../lib/url-sign")>()),
  useSignedURL: (u?: string) => (u ? `${u}${u.includes("?") ? "&" : "?"}sig=test` : undefined),
  useSignedURLs: (urls: readonly string[]) => urls.map((u) => (u ? `${u}${u.includes("?") ? "&" : "?"}sig=test` : undefined)),
}));

import { t } from "../../i18n";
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
const at = "2026-12-20T08:00:00Z";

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
    note: "Reply to [Alice 16:30] original message:\nIs the release build ready?",
    mentions: [{ id: "1001", name: "Alice" }, { id: "1002", name: "Bob" }],
    draft: "@Alice @Bob release build is ready.",
  },
  ...overrides,
});

const entry = (key: string) => host.querySelector<HTMLButtonElement>(`[data-assistant-actionbar] [data-tray-entry="${key}"]`)!;
const openNeedsRows = () =>
  act(async () => {
    host.querySelectorAll<HTMLButtonElement>('button[data-needs-row][aria-expanded="false"]').forEach((b) => b.click());
  });
const setTextareaValue = (textarea: HTMLTextAreaElement, value: string) => {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  setter?.call(textarea, value);
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
};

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

describe("standalone outgoing drafts in Needs you", () => {
  it("shows target/@mentions, renders note quote above ReplyDraftEditor, edits and sends via /feed/{id}/send", async () => {
    let resolveSend!: (v: unknown) => void;
    api.mockImplementation((path: string) => {
      if (path === "/managers") return Promise.resolve({ managers: [] });
      if (path === "/assistant/feed/draft-lark-1/send") {
        return new Promise((resolve) => { resolveSend = resolve; });
      }
      return Promise.resolve({});
    });

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
    });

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

    // Original-message quote block renders above upstream ReplyDraftEditor with pre-wrap.
    const noteEl = card.querySelector<HTMLElement>('[data-testid="draft-note"]')!;
    expect(noteEl.textContent).toContain("Is the release build ready?");
    expect(noteEl.className).toContain("whitespace-pre-wrap");
    const actionsBar = card.querySelector<HTMLElement>("[data-draft-actions]")!;
    expect(actionsBar.className).toContain("sticky");
    expect(actionsBar.className).toContain("bottom-[var(--chat-sticky-bottom,0px)]");
    const textarea = card.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(textarea.className).toContain("max-h-[45vh]");
    expect(noteEl.compareDocumentPosition(textarea) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    // Edit text and click Send.
    await act(async () => setTextareaValue(textarea, "@Alice release build is verified and live."));
    const sendBtn = card.querySelector<HTMLButtonElement>('[data-testid="message-draft-send"]')!;
    const discardBtn = card.querySelector<HTMLButtonElement>('[data-testid="message-draft-discard"]')!;
    expect(discardBtn.textContent?.trim()).toBe(t("assistant-task-actions.discard_draft"));
    expect(api.mock.calls.filter(([p]) => String(p).includes("/send"))).toHaveLength(0);

    await act(async () => sendBtn.click());
    expect(api).toHaveBeenCalledWith(
      "/assistant/feed/draft-lark-1/send",
      expect.objectContaining({ method: "POST", json: { text: "@Alice release build is verified and live." } }),
    );

    const sentItem: FeedItem = {
      ...makeDraft(),
      body: { ...makeDraft().body, sent_at: "2026-12-20T08:05:00Z", sent: "@Alice release build is verified and live." },
    };
    await act(async () => resolveSend({ item: sentItem, already: false }));
    expect(toast).toHaveBeenCalledWith(t("assistant-task-actions.outgoing_sent_done"), "ok");
    expect(host.querySelector('[data-needs-row="message:draft-lark-1"]')).toBeNull();
  });

  it("discards an outgoing draft via /feed/{id}/dismiss and restores it via undo-dismiss", async () => {
    const dismissedItem: FeedItem = {
      ...makeDraft(),
      body: { ...makeDraft().body, dismissed_at: "2026-12-20T08:06:00Z", dismissal_id: "dec_123" },
    };
    api.mockImplementation((path: string) => {
      if (path === "/managers") return Promise.resolve({ managers: [] });
      if (path === "/assistant/feed/draft-lark-1/dismiss") return Promise.resolve({ item: dismissedItem, dismissal_id: "dec_123" });
      if (path === "/assistant/feed/draft-lark-1/undo-dismiss") return Promise.resolve({ item: makeDraft() });
      return Promise.resolve({});
    });

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
    });

    await act(async () => entry("needs").click());
    await openNeedsRows();
    await vi.waitFor(() => expect(host.querySelector('[data-testid="message-draft-discard"]')).not.toBeNull());

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="message-draft-discard"]')!.click());
    expect(api).toHaveBeenCalledWith(
      "/assistant/feed/draft-lark-1/dismiss",
      expect.objectContaining({ method: "POST" }),
    );
    expect(host.querySelector('[data-needs-row="message:draft-lark-1"]')).toBeNull();

    const undoAction = toast.mock.calls[0]?.[2] as { run?: () => void } | undefined;
    expect(undoAction?.run).toBeTypeOf("function");
    await act(async () => undoAction!.run!());
    expect(api).toHaveBeenCalledWith(
      "/assistant/feed/draft-lark-1/undo-dismiss",
      expect.objectContaining({ method: "POST", json: { dismissal_id: "dec_123" } }),
    );
  });

  it("renders PNG and GIF thumbnails with signed preview URLs, zoom lightbox, broken fallback, and image-only send", async () => {
    const mediaDraft = makeDraft({
      id: "draft-media-1",
      body: {
        source: "lark",
        chat: "QA Group",
        chat_id: "oc_qa_1",
        tool: "lark_send",
        draft: "",
        images: [
          { id: "img_1", path: "/cache/img_1.png", name: "closeup.png", mime: "image/png", size: 24576, width: 640, height: 360 },
          { id: "img_2", path: "/cache/img_2.gif", name: "flow.gif", mime: "image/gif", size: 153600, width: 480, height: 320 },
        ],
      },
    });
    getFeedState().feeds[conversation] = [mediaDraft];

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
      await import("../chat/ImageViewer");
    });

    await act(async () => entry("needs").click());
    const folded = host.querySelector<HTMLButtonElement>('button[data-needs-row="message:draft-media-1"]')!;
    expect(folded.textContent).toContain(t("assistant-task-actions.draft_images_badge", { count: 2 }));

    await openNeedsRows();
    await vi.waitFor(() => expect(host.querySelector('[data-testid="draft-images"]')).not.toBeNull());

    const card = host.querySelector<HTMLElement>('[data-testid="message-card"]')!;
    const thumbs = [...card.querySelectorAll<HTMLButtonElement>('[data-testid="draft-image-thumb"]')];
    expect(thumbs).toHaveLength(2);
    const imgs = [...card.querySelectorAll<HTMLImageElement>('[data-testid="draft-images"] img')];
    expect(imgs).toHaveLength(2);
    expect(imgs[0].getAttribute("src")).toContain("/api/v1/assistant/feed/draft-media-1/media/0");
    expect(imgs[0].getAttribute("src")).toContain("sig=test");
    expect(imgs[1].getAttribute("src")).toContain("/api/v1/assistant/feed/draft-media-1/media/1");
    expect(card.textContent).toContain("640×360");
    expect(card.textContent).toContain("flow.gif");

    // Image-only outgoing draft allows clicking Send even when text is empty.
    const sendBtn = card.querySelector<HTMLButtonElement>('[data-testid="message-draft-send"]')!;
    expect(sendBtn.disabled).toBe(false);

    // Clicking first thumbnail opens zoomed ImageViewer dialog.
    await act(async () => thumbs[0].click());
    await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')).not.toBeNull());

    // Broken image triggers inline error placeholder.
    await act(async () => {
      imgs[1].dispatchEvent(new Event("error"));
    });
    expect(card.querySelector('[data-testid="draft-image-broken"]')?.textContent).toContain(
      t("assistant-task-actions.draft_image_missing"),
    );
  });

  it("renders inline <video controls playsInline> preview for staged videos and crisp file chips for ordinary files", async () => {
    const mediaDraft = makeDraft({
      id: "draft-video-file-1",
      body: {
        source: "larkx",
        chat: "QA Group",
        chat_id: "oc_qa_2",
        tool: "larkx_send",
        draft: "",
        files: [
          {
            id: "file_vid_1",
            path: "/cache/file_vid_1.mp4",
            name: "walkthrough-recording.mp4",
            mime: "video/mp4",
            size: 3 * 1024 * 1024,
            kind: "video",
          },
          {
            id: "file_doc_1",
            path: "/cache/file_doc_1.pdf",
            name: "release-checklist-2026-very-long-filename.pdf",
            mime: "application/pdf",
            size: 512 * 1024,
            kind: "file",
          },
          {
            id: "file_zip_1",
            path: "/cache/file_zip_1.zip",
            name: "diagnostics.zip",
            mime: "application/zip",
            size: 2048,
            kind: "file",
          },
        ],
      },
    });
    getFeedState().feeds[conversation] = [mediaDraft];

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
    });

    await act(async () => entry("needs").click());
    const folded = host.querySelector<HTMLButtonElement>('button[data-needs-row="message:draft-video-file-1"]')!;
    expect(folded.textContent).toContain(t("assistant-task-actions.draft_video_badge"));
    expect(folded.textContent).toContain(t("assistant-task-actions.draft_files_badge", { count: 2 }));

    await openNeedsRows();
    await vi.waitFor(() => expect(host.querySelector('[data-testid="draft-video-player"]')).not.toBeNull());

    const card = host.querySelector<HTMLElement>('[data-testid="message-card"]')!;
    const video = card.querySelector<HTMLVideoElement>('[data-testid="draft-video-player"]')!;
    expect(video.controls).toBe(true);
    expect(video.playsInline).toBe(true);
    expect(video.getAttribute("preload")).toBe("metadata");
    expect(video.getAttribute("src")).toContain("/api/v1/assistant/feed/draft-video-file-1/file/0");
    expect(video.getAttribute("src")).toContain("sig=test");
    expect(card.textContent).toContain("walkthrough-recording.mp4");
    expect(card.textContent).toContain("3.0 MB");

    const chips = [...card.querySelectorAll<HTMLElement>('[data-testid="draft-file-chip"]')];
    expect(chips).toHaveLength(2);
    expect(chips[0].textContent).toContain("release-checklist-2026-very-long-filename.pdf");
    expect(chips[0].querySelector('[data-testid="draft-file-type"]')?.textContent).toBe("PDF");
    expect(chips[0].textContent).toContain("512.0 KB");
    const dl0 = chips[0].querySelector<HTMLAnchorElement>('[data-testid="draft-file-download"]')!;
    expect(dl0.getAttribute("href")).toContain("/api/v1/assistant/feed/draft-video-file-1/file/1?download=1");
    expect(dl0.getAttribute("download")).toBe("release-checklist-2026-very-long-filename.pdf");

    expect(chips[1].textContent).toContain("diagnostics.zip");
    expect(chips[1].querySelector('[data-testid="draft-file-type"]')?.textContent).toBe("ZIP");
    expect(chips[1].textContent).toContain("2.0 KB");

    // Video/file-only outgoing draft allows clicking Send even when text is empty.
    const sendBtn = card.querySelector<HTMLButtonElement>('[data-testid="message-draft-send"]')!;
    expect(sendBtn.disabled).toBe(false);

    // Video load error renders graceful fallback without breaking the card.
    await act(async () => {
      video.dispatchEvent(new Event("error"));
    });
    expect(card.querySelector('[data-testid="draft-video-broken"]')?.textContent).toContain(
      t("assistant-task-actions.draft_video_missing"),
    );
  });

  it("removes a withdrawn/superseded outgoing draft from Needs you immediately", async () => {
    const v1 = makeDraft({ id: "draft-v1" });
    const v2 = makeDraft({
      id: "draft-v2",
      body: { ...makeDraft().body, draft: "@Alice updated draft v2." },
    });
    getFeedState().feeds[conversation] = [v1];

    await act(async () => {
      root.render(<StrictMode><AssistantActionBar conversation={conversation} /></StrictMode>);
      await import("./MessageDraft");
    });

    await act(async () => entry("needs").click());
    expect(host.querySelector('[data-needs-row="message:draft-v1"]')).not.toBeNull();

    // Hub broadcasts v1 withdrawn (with dismissed_at + withdrawn_at + superseded_by) and new v2.
    const { receiveFeedItems } = await import("../../lib/feed");
    await act(async () => {
      receiveFeedItems([
        {
          ...v1,
          body: {
            ...v1.body,
            dismissed_at: "2026-12-20T08:05:00Z",
            dismissal_id: "wdr_abc123",
            withdrawn_at: "2026-12-20T08:05:00Z",
            withdrawn_reason: "Replaced by newer draft",
            superseded_by: "draft-v2",
          },
        },
        v2,
      ]);
    });

    expect(host.querySelector('[data-needs-row="message:draft-v1"]')).toBeNull();
    expect(host.querySelector('[data-needs-row="message:draft-v2"]')).not.toBeNull();
  });
});
