// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { toast } from "../../ui/atoms";
import { Composer, type Outgoing } from "./Composer";

type DeferredRead = {
  file: File;
  resolve: (p: { mime: string; data: string }) => void;
  reject: (err: Error) => void;
};
const reads: DeferredRead[] = [];

vi.mock("../../lib/attachments", async (orig) => ({
  ...(await orig<typeof import("../../lib/attachments")>()),
  imagePayload: (file: File) =>
    new Promise<{ mime: string; data: string }>((resolve, reject) => {
      reads.push({ file, resolve, reject });
    }),
}));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let urlSeq = 0;

beforeAll(async () => {
  await loadPages();
});

beforeEach(() => {
  reads.length = 0;
  urlSeq = 0;
  vi.mocked(toast).mockReset();
  vi.stubGlobal("matchMedia", (query: string) => ({
    media: query,
    matches: query.includes("fine"),
    addEventListener() {},
    removeEventListener() {},
  }));
  URL.createObjectURL = vi.fn(() => `blob:race/${++urlSeq}`);
  URL.revokeObjectURL = vi.fn();
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const pasteFiles = (files: File[]) => {
  const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
  const event = new Event("paste", { bubbles: true, cancelable: true });
  Object.defineProperty(event, "clipboardData", { value: { files } });
  act(() => {
    textarea.dispatchEvent(event);
  });
};

const typeText = (value: string) => {
  const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
  act(() => {
    setter.call(textarea, value);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

const pressEnter = () => {
  const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
  act(() => {
    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  });
};

describe("Composer async image paste race protection", () => {
  it("disables Send while reading, shows status, and awaits pending image reads on Enter without dropping the image", async () => {
    const onSend = vi.fn(async (_m: Outgoing) => true);
    act(() => root.render(<Composer draftKey="race-1" placeholder="" onSend={onSend} />));

    typeText("Look at this screenshot");
    pasteFiles([new File(["img-1"], "shot.png", { type: "image/png" })]);

    // Reading status is visible and Send button is disabled while readImage is in flight.
    expect(host.querySelector('[data-testid="composer-reading-images"]')?.textContent).toContain(t("chat-composer.reading_images"));
    expect(host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.disabled).toBe(true);

    // Pressing Enter twice immediately while readImage is still pending waits for the read and submits once with the image.
    pressEnter();
    pressEnter();
    expect(onSend).not.toHaveBeenCalled();

    await act(async () => {
      reads[0].resolve({ mime: "image/png", data: btoa("img-1") });
    });
    await vi.waitFor(() => expect(onSend).toHaveBeenCalledTimes(1));
    expect(onSend).toHaveBeenCalledWith({
      text: "Look at this screenshot",
      images: [{ mime: "image/png", data: btoa("img-1") }],
    });
    expect(host.querySelector('[data-testid="composer-reading-images"]')).toBeNull();
  });

  it("shows an explicit error toast when an image fails to read without dropping sibling images", async () => {
    const onSend = vi.fn(async (_m: Outgoing) => true);
    act(() => root.render(<Composer draftKey="race-2" placeholder="" onSend={onSend} />));

    pasteFiles([
      new File(["bad"], "broken.png", { type: "image/png" }),
      new File(["good"], "ok.png", { type: "image/png" }),
    ]);
    expect(reads).toHaveLength(2);

    await act(async () => {
      reads[0].reject(new Error("decode failed"));
      reads[1].resolve({ mime: "image/png", data: btoa("good") });
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(toast).toHaveBeenCalledWith(t("chat-composer.image_read_failed", { name: "broken.png" }), "error");
    expect(host.querySelector('[data-testid="composer-reading-images"]')).toBeNull();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.disabled).toBe(false);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click());
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(onSend).toHaveBeenCalledWith({
      text: "",
      images: [{ mime: "image/png", data: btoa("good") }],
    });
  });

  it("removes only the sent image batch and preserves a newly pasted image during in-flight send", async () => {
    let finishFirstSend!: (ok: boolean) => void;
    const onSend = vi
      .fn<(_m: Outgoing) => Promise<boolean>>()
      .mockImplementationOnce(() => new Promise<boolean>((resolve) => { finishFirstSend = resolve; }))
      .mockResolvedValueOnce(true);

    act(() => root.render(<Composer draftKey="race-3" placeholder="" onSend={onSend} />));

    // Paste first image and wait for it to finish reading.
    pasteFiles([new File(["first"], "first.png", { type: "image/png" })]);
    await act(async () => {
      reads[0].resolve({ mime: "image/png", data: btoa("first") });
      await Promise.resolve();
    });

    // Click Send for first image; while onSend is still in-flight, immediately paste second image.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click());
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(onSend.mock.calls[0][0].images).toEqual([{ mime: "image/png", data: btoa("first") }]);

    pasteFiles([new File(["second"], "second.png", { type: "image/png" })]);
    await act(async () => {
      reads[1].resolve({ mime: "image/png", data: btoa("second") });
      await Promise.resolve();
    });

    // Finish first send: second image must remain intact in the tray!
    await act(async () => {
      finishFirstSend(true);
      await Promise.resolve();
    });
    expect(host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.disabled).toBe(false);

    // Send second image cleanly.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click());
    expect(onSend).toHaveBeenCalledTimes(2);
    expect(onSend.mock.calls[1][0].images).toEqual([{ mime: "image/png", data: btoa("second") }]);
  });

  it("restores sent images before any newly pasted image when onSend returns false", async () => {
    let finishFirstSend!: (ok: boolean) => void;
    const onSend = vi
      .fn<(_m: Outgoing) => Promise<boolean>>()
      .mockImplementationOnce(() => new Promise<boolean>((resolve) => { finishFirstSend = resolve; }))
      .mockResolvedValueOnce(true);

    act(() => root.render(<Composer draftKey="race-4" placeholder="" onSend={onSend} />));

    pasteFiles([new File(["first"], "first.png", { type: "image/png" })]);
    await act(async () => {
      reads[0].resolve({ mime: "image/png", data: btoa("first") });
      await Promise.resolve();
    });

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click());

    pasteFiles([new File(["second"], "second.png", { type: "image/png" })]);
    await act(async () => {
      reads[1].resolve({ mime: "image/png", data: btoa("second") });
      await Promise.resolve();
    });

    // First send returns false: both images must be preserved and sent together on retry.
    await act(async () => {
      finishFirstSend(false);
      await Promise.resolve();
    });

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click());
    expect(onSend).toHaveBeenCalledTimes(2);
    expect(onSend.mock.calls[1][0].images).toEqual([
      { mime: "image/png", data: btoa("first") },
      { mime: "image/png", data: btoa("second") },
    ]);
  });
});
