// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { TurnImages } from "./TurnImages";

it("keeps the measured strip height and first tile when a second image arrives", () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  const host = document.createElement("div");
  const root = createRoot(host);
  const photos = ["one", "two"].map((key) => ({ key, label: key, source: "read" as const, path: `/images/${key}.png` }));
  try {
    act(() => root.render(<TurnImages images={photos.slice(0, 1)} mid="m" sid="s" />));
    const first = host.querySelector("button")!;
    const strip = first.parentElement!;
    const height = strip.style.height;
    expect(parseFloat(height)).toBeGreaterThan(0);
    act(() => root.render(<TurnImages images={photos} mid="m" sid="s" />));
    expect(strip.children).toHaveLength(2);
    expect(strip.firstElementChild).toBe(first);
    expect(strip.style.height).toBe(height);
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});
