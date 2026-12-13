/// <reference types="node" />
// Health is a secondary lazy route: neither its component nor its i18n namespace may enter the first screen.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import startup from "./i18n/startup-namespaces.json";

const source = readFileSync(new URL("./App.tsx", import.meta.url), "utf8");

describe("the health route", () => {
  it("loads lazily on route intent and keeps health out of startup-namespaces", () => {
    expect(source).not.toMatch(/^import[^;]*from\s+["']\.\/views\/health\/Health["']/m);
    expect(source).toMatch(/lazyPage\(\(\) => import\("\.\/views\/health\/Health"\)\.then\(\(m\) => m\.Health\), \{ routes: \["health"\] \}\)/);
    expect(startup).not.toContain("health");
    expect(startup).toContain("sidebar");
  });

  it("resolves the dynamic import to the Health component", async () => {
    const m = await import("./views/health/Health");
    expect(typeof m.Health).toBe("function");
  }, 30_000);
});
