// @vitest-environment jsdom
// Verifies credential-scoped isolation, gap=0 persistence, cross-tab account switching, and deletion/sign-out cleanup
// for chat-reading-place storage.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setPairedToken, setToken } from "./api";
import { clearReadingPlace, clearReadingPlaces, readReadingPlace, readingWindow, saveReadingPlace } from "./chat-reading-place";
import { rememberConversationDeleted, clearConversationDeletions } from "./conversation-deleted";
import { CREDENTIAL_EPOCH_KEY, renewCredentialEpoch } from "./credential-epoch";

describe("chat-reading-place credential scoping and gap=0 persistence", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    clearConversationDeletions();
    clearReadingPlaces();
  });

  afterEach(() => {
    clearReadingPlaces();
    clearConversationDeletions();
    localStorage.clear();
    sessionStorage.clear();
  });

  it("isolates reading places across cross-tab credential switches without requiring reset() in the current tab", () => {
    localStorage.setItem("persona.token", "tok-account-A");
    saveReadingPlace("m/s", { line: "seg:a1#0", offset: -12, gap: 400 });
    expect(readReadingPlace("m/s")).toEqual({ line: "seg:a1#0", offset: -12, gap: 400 });

    // Storage keys must never contain the raw credential token.
    const keysA = Array.from({ length: sessionStorage.length }, (_, i) => sessionStorage.key(i)!);
    expect(keysA.length).toBe(1);
    expect(keysA[0]).not.toContain("tok-account-A");
    expect(sessionStorage.getItem(keysA[0])).not.toContain("tok-account-A");

    // Simulate another tab switching to Account B (localStorage changes, current tab did NOT call reset()).
    localStorage.setItem("persona.token", "tok-account-B");
    expect(readReadingPlace("m/s")).toBeUndefined();

    // Old account's sessionStorage key must have been purged rather than left behind.
    expect(sessionStorage.getItem(keysA[0])).toBeNull();
  });

  it("keeps one reading window in tab memory and fences it by manager and sign-in", () => {
    setToken("tok-a");
    const page = { machineID: "m", sessionID: "s", manager: "first", hasMore: true, items: [
      { seq: 1, id: "u", role: "user" as const, kind: "text" as const, text: "reading window contents" },
    ] };
    const place = { line: "seg:u", offset: -1.25, gap: 300 };
    saveReadingPlace("m/s", place, undefined, page);
    expect(readingWindow("m", "s", "first")).toBe(page);
    expect(readingWindow("m", "s", "second")).toBeUndefined();
    expect(JSON.stringify(sessionStorage)).not.toContain("reading window contents");
    setToken("tok-b");
    expect(readingWindow("m", "s", "first")).toBeUndefined();
  });

  it("isolates reading places when re-pairing renews credentialEpoch even with the same token", () => {
    setPairedToken("tok-same", "dev-1");
    saveReadingPlace("m/s", { line: "seg:a1#0", offset: 0, gap: 320 });
    expect(readReadingPlace("m/s")).toEqual({ line: "seg:a1#0", offset: 0, gap: 320 });

    // Simulate another tab renewing credentialEpoch while keeping the same token string.
    renewCredentialEpoch();
    expect(readReadingPlace("m/s")).toBeUndefined();
    expect(localStorage.getItem(CREDENTIAL_EPOCH_KEY)).toBeTruthy();
  });

  it("persists and reloads gap=0 (unpinned at bottom) across same-account same-tab reloads", async () => {
    localStorage.setItem("persona.token", "tok-account-A");
    saveReadingPlace("m/s", { gap: 400, offset: 0 });
    expect(readReadingPlace("m/s")?.gap).toBe(400);

    // Overwrite with gap = 0 (user manually scrolled back to 0 px while remaining unpinned).
    saveReadingPlace("m/s", { gap: 0, offset: 0 });
    expect(readReadingPlace("m/s")).toEqual({ offset: 0, gap: 0 });

    vi.resetModules();
    const reloaded = await import("./chat-reading-place");
    expect(reloaded.readReadingPlace("m/s")).toEqual({ offset: 0, gap: 0 });
  });

  it("clears all scoped entries on setToken change and deletes only the deleted conversation on conversation deletion", () => {
    setToken("tok-1");
    saveReadingPlace("m/a", { gap: 200, offset: 0 });
    saveReadingPlace("m/b", { gap: 300, offset: 0 });

    rememberConversationDeleted("m", "a");
    expect(readReadingPlace("m/a")).toBeUndefined();
    expect(readReadingPlace("m/b")).toEqual({ gap: 300, offset: 0 });

    clearReadingPlace("m/b");
    expect(readReadingPlace("m/b")).toBeUndefined();

    saveReadingPlace("m/c", { gap: 150, offset: 0 });
    setToken("tok-2");
    expect(readReadingPlace("m/c")).toBeUndefined();
    expect(sessionStorage.length).toBe(0);
  });
});
