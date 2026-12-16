// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { t } from "../../i18n";
import { LIVE_STALE_MS, shownLive } from "../../lib/live";
import type { Interaction } from "../../lib/types";
import { approvalLabel, retryLabel } from "./LiveHeader";

const card: Interaction = {
  kind: "permission", id: "ix", machine_id: "m", session_id: "s",
  tool_name: "larkx_send", tool_title: "Send message", summary: "private body",
};

describe("foreground status", () => {
  it("needs an explicit approval device and cancel capability together", () => {
    for (const ix of [card, { ...card, can_cancel: true, approval_target: "phone" }, { ...card, approval_can_cancel: true }]) {
      expect(approvalLabel(ix)).toEqual({ label: t("chat-workgroup.approval"), phone: false });
    }
    const phone = { ...card, approval_can_cancel: true, approval_target: "phone" };
    expect(approvalLabel(phone).hint).toBe(t("chat-workgroup.cancel"));
    expect(approvalLabel(phone).label).toContain("Send message");
    expect(approvalLabel(phone).label).not.toContain("private body");
    expect(approvalLabel({ ...phone, editable_text: "body" }).hint).toBe(t("chat-workgroup.edit"));
  });

  it("allows a missing maximum and never displays raw reasons or guessed attempts", () => {
    const label = t("chat-workgroup.retrying");
    expect(retryLabel({ retrying: true })).toBe(label);
    expect(retryLabel({ retry_error: "private", retry_attempt: -2 })).toBe(label);
    expect(retryLabel({ retry_error: "network", retry_attempt: 2 })).toBe(t("chat-workgroup.attempt", { label: t("chat-workgroup.network"), n: 2 }));
  });

  it("keeps a boolean retry through a long backoff only while still working", () => {
    const entry = { live: { retrying: true }, at: 0 };
    expect(shownLive(entry, true, LIVE_STALE_MS * 3)).toEqual(entry.live);
    expect(shownLive(entry, false, 1)).toBeNull();
  });
});
