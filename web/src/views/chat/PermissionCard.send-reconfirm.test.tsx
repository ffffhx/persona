// @vitest-environment jsdom
// The second confirmation of an outward send card (lib/send-reconfirm.ts): a card past its reconfirm_after says when it
// was drafted and takes two steps to allow, with ack_stale on the confirmed answer alone; a fresh one, a card without
// the field and every Deny are as before.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { setConfirmationEnabled } from "../../lib/approval-confirmation";
import { whenExact } from "../../lib/format";
import { loadPages } from "../../lib/lazy-page";
import { SEND_RECONFIRM_SETTLE_MS } from "../../lib/send-reconfirm";
import { sha256HexSync } from "../../lib/sha256";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { InteractionCard } from "./Interactions";

await loadPages();

const apiState = vi.hoisted(() => ({
  calls: [] as { path: string; body: Record<string, unknown> }[],
  fail: null as null | (() => unknown),
}));

// the rest of lib/ops stays real: pages that loadPages() loads read its constants as they load
vi.mock("../../lib/ops", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/ops")>(),
  apiOp: vi.fn(async (path: string, init: { json: Record<string, unknown> }) => {
    apiState.calls.push({ path, body: init.json });
    if (apiState.fail) throw apiState.fail();
    return {};
  }),
}));

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MINUTE = 60_000;
const at = (ms: number) => new Date(Date.now() + ms).toISOString();

/** An outward send card drafted `age` minutes (and half a minute, clear of the shared clock's 15-second step) ago; the
 *  hub's window is 30 minutes. */
function sendCard(age: number, overrides: Partial<Interaction> = {}): Interaction {
  return {
    id: "p_send_1",
    machine_id: "m",
    session_id: "s",
    kind: "permission",
    tool_name: "message_send",
    summary: "Send update to Project Alpha",
    outward_write: true,
    created_at: at(-age * MINUTE - MINUTE / 2),
    reconfirm_after: at((30 - age) * MINUTE - MINUTE / 2),
    ...overrides,
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  apiState.calls.length = 0;
  apiState.fail = null;
  setConfirmationEnabled(false);
  Object.assign(getState(), {
    sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] },
    interactions: [],
    answered: {},
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  vi.useRealTimers();
  setConfirmationEnabled(true);
  host.remove();
});

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === text);
const click = async (text: string) => {
  act(() => button(text)!.click());
  await flush();
};
const show = async (ix: Interaction) => {
  act(() => root.render(<InteractionCard ix={ix} />));
  await flush();
};
const notice = () => host.querySelector("[data-send-stale-notice]")?.textContent;
// "Send anyway" ignores a press that follows Allow at once (SEND_RECONFIRM_SETTLE_MS): let that moment pass first.
const settle = async () => {
  if (vi.isFakeTimers()) act(() => { vi.advanceTimersByTime(SEND_RECONFIRM_SETTLE_MS); });
  else await new Promise((done) => setTimeout(done, SEND_RECONFIRM_SETTLE_MS + 30));
};
const ALLOW = () => t("chat-interactions.allow");
const SEND_ANYWAY = () => t("chat-interactions.stale_send_confirm_action");
const RESOLVE = "/interactions/p_send_1/resolve";

describe("PermissionCard: an outward send card's second confirmation", () => {
  it("allows a fresh send card in one click, without ack_stale, and says when it was drafted", async () => {
    await show(sendCard(5));
    expect(host.querySelector("[data-send-drafted]")?.textContent).toBe(t("chat-interactions.stale_send_drafted", { when: "5 minutes ago" }));
    expect(notice()).toBeUndefined();

    await click(ALLOW());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true } }]);
  });

  it("does not send a stale card on the first click: it asks with the drafted time, then sends with ack_stale", async () => {
    const ix = sendCard(45);
    await show(ix);
    expect(host.querySelector("[data-send-drafted] time")?.textContent).toBe(t("chat-interactions.stale_send_drafted", { when: "45 minutes ago" }));
    expect(notice()).toBe(t("chat-interactions.stale_send_notice", { count: 30 }));
    expect(notice()).toContain("30 minutes");

    await click(ALLOW());
    expect(apiState.calls).toEqual([]);
    expect(button(ALLOW())).toBeUndefined();
    expect(notice()).toBe(t("chat-interactions.stale_send_confirm", { time: whenExact(ix.created_at) }));
    // the focus lands on Cancel, never on the button that sends
    expect(document.activeElement?.textContent).toBe(t("common.cancel"));

    await settle();
    await click(SEND_ANYWAY());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true, ack_stale: true } }]);
  });

  it("sends nothing when the second confirmation is cancelled, and asks again on the next Allow", async () => {
    await show(sendCard(45));
    await click(ALLOW());
    await click(t("common.cancel"));
    expect(apiState.calls).toEqual([]);
    expect(button(SEND_ANYWAY())).toBeUndefined();
    expect(notice()).toBe(t("chat-interactions.stale_send_notice", { count: 30 }));

    await click(ALLOW());
    expect(apiState.calls).toEqual([]);
    expect(button(SEND_ANYWAY())).toBeDefined();
  });

  it("leaves a card without reconfirm_after as it was, however old", async () => {
    await show(sendCard(600, { reconfirm_after: undefined }));
    expect(host.querySelector("[data-send-drafted]")).toBeNull();

    await click(ALLOW());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true } }]);
  });

  it("does not take a double touch on Allow as the confirmation", async () => {
    await show(sendCard(45));
    await click(ALLOW());
    // the second press of the same touch lands on "Send anyway", which took Allow's place
    await click(SEND_ANYWAY());
    expect(apiState.calls).toEqual([]);
    expect(button(SEND_ANYWAY())).toBeDefined();

    await settle();
    await click(SEND_ANYWAY());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true, ack_stale: true } }]);
  });

  it("denies a stale card in one click, with no ack_stale", async () => {
    await show(sendCard(45));
    await click(t("chat-interactions.deny"));
    expect(apiState.calls).toHaveLength(1);
    expect(apiState.calls[0].body).toMatchObject({ allow: false });
    expect(apiState.calls[0].body).not.toHaveProperty("ack_stale");
  });

  it("turns stale while it stays open, without a reload", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    await show(sendCard(1));
    expect(notice()).toBeUndefined();

    act(() => { vi.advanceTimersByTime(30 * MINUTE); });
    await flush();
    expect(notice()).toBe(t("chat-interactions.stale_send_notice", { count: 30 }));
    expect(host.querySelector("[data-send-drafted] time")?.textContent).toBe(t("chat-interactions.stale_send_drafted", { when: "31 minutes ago" }));

    await click(ALLOW());
    expect(apiState.calls).toEqual([]);
    await settle();
    await click(SEND_ANYWAY());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true, ack_stale: true } }]);
  });

  it("asks on the Allow itself in the seconds before the shared clock's next tick", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    await show(sendCard(29));
    // past reconfirm_after by the wall clock; no tick has redrawn the card yet
    vi.setSystemTime(Date.now() + MINUTE + 1_000);
    await click(ALLOW());
    expect(apiState.calls).toEqual([]);
    expect(button(SEND_ANYWAY())).toBeDefined();
  });

  it("takes the hub's refusal on a card this browser's clock still calls fresh: it stays, and the next Allow asks", async () => {
    await show(sendCard(5));
    apiState.fail = () => new ApiError(409, "send_reconfirm_required", { code: "send_reconfirm_required" });
    await click(ALLOW());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true } }]);
    expect(button(ALLOW())).toBeDefined();
    expect(notice()).toBe(t("chat-interactions.stale_send_notice", { count: 30 }));

    apiState.fail = null;
    await click(ALLOW());
    expect(apiState.calls).toHaveLength(1);
    await settle();
    await click(SEND_ANYWAY());
    expect(apiState.calls[1]).toEqual({ path: RESOLVE, body: { allow: true, ack_stale: true } });
  });

  it("puts Always allow through the same step", async () => {
    await show(sendCard(45, { tool_name: "Bash", tool_input: { command: "git status" }, summary: undefined, outward_write: undefined }));
    await click(t("chat-interactions.always_allow"));
    expect(apiState.calls).toEqual([]);
    await settle();
    await click(SEND_ANYWAY());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true, always: true, ack_stale: true } }]);
  });

  it("keeps the hard-block acknowledgment and the approved text's digest on the confirmed answer", async () => {
    const draft = "The rollout is ready now.";
    await show(sendCard(45, {
      editable_text: draft,
      draft_sha256: sha256HexSync(draft),
      lint_report: { lang: "en", hard_blocks: [{ code: "POLARITY_FLIP", msg: "Polarity reversed compared to source" }] },
    }));
    expect(button(ALLOW())!.disabled).toBe(true);
    act(() => host.querySelector<HTMLInputElement>("[data-voice-lint-ack]")!.click());
    await flush();

    await click(ALLOW());
    expect(apiState.calls).toEqual([]);
    await settle();
    await click(SEND_ANYWAY());
    expect(apiState.calls).toEqual([{
      path: RESOLVE,
      body: { allow: true, ack_hard_blocks: true, ack_stale: true, approved_text_sha256: sha256HexSync(draft) },
    }]);
  });

  it("asks once, with the drafted time, where outward actions are confirmed anyway", async () => {
    setConfirmationEnabled(true);
    await show(sendCard(45));
    await click(ALLOW());
    expect(apiState.calls).toEqual([]);
    expect(button(t("approval-impact.confirm"))).toBeUndefined();
    await settle();
    await click(SEND_ANYWAY());
    expect(apiState.calls).toEqual([{ path: RESOLVE, body: { allow: true, ack_stale: true } }]);
  });
});
