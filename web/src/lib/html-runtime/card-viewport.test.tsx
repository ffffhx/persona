// @vitest-environment jsdom
import { act, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { rememberedCardHeight, useCardViewport } from "./card-viewport";
import { HIDDEN_GRACE_MS } from "./limits";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface RecordedIO {
  cb: IntersectionObserverCallback;
  options?: IntersectionObserverInit;
  target?: Element;
}

describe("useCardViewport hysteresis and height retention", () => {
  let host: HTMLDivElement;
  let root: Root;
  let observers: RecordedIO[];
  const origIO = globalThis.IntersectionObserver;

  beforeEach(() => {
    vi.useFakeTimers();
    observers = [];
    class MockIO {
      rec: RecordedIO;
      constructor(cb: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        this.rec = { cb, options };
        observers.push(this.rec);
      }
      observe(target: Element) {
        this.rec.target = target;
      }
      unobserve() {}
      disconnect() {}
      takeRecords() {
        return [];
      }
    }
    globalThis.IntersectionObserver = MockIO as unknown as typeof IntersectionObserver;
    host = document.createElement("div");
    host.setAttribute("data-chat-scroll", "");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    globalThis.IntersectionObserver = origIO;
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("uses 200px/400px hysteresis rooted at [data-chat-scroll] and remembers border-box height", async () => {
    let latestVisible = false;
    function Probe({ measured, cacheKey }: { measured: boolean; cacheKey: string }) {
      const box = useRef<HTMLDivElement>(null);
      latestVisible = useCardViewport(box, measured, cacheKey);
      return <div ref={box} data-probe="" />;
    }

    await act(async () => {
      root.render(<Probe measured={false} cacheKey="conv:card:chart:1" />);
    });
    expect(observers).toHaveLength(2);
    expect(observers[0]?.options).toEqual({ root: host, rootMargin: "200px 0px" });
    expect(observers[1]?.options).toEqual({ root: host, rootMargin: "400px 0px" });

    const el = host.querySelector<HTMLDivElement>("[data-probe]")!;
    vi.spyOn(el, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 600, 678));

    // Enter near zone -> becomes visible.
    await act(async () => {
      observers[0]!.cb([{ isIntersecting: true, target: el } as unknown as IntersectionObserverEntry], {} as IntersectionObserver);
    });
    expect(latestVisible).toBe(true);

    // Measure height while live.
    await act(async () => {
      root.render(<Probe measured={true} cacheKey="conv:card:chart:1" />);
    });
    expect(rememberedCardHeight("conv:card:chart:1")).toBe(678);
    expect(el.style.getPropertyValue("--card-measured-height")).toBe("678px");

    // Crossing the 200px near edge does NOT tear down while still inside the 400px far zone.
    await act(async () => {
      observers[0]!.cb([{ isIntersecting: false, target: el } as unknown as IntersectionObserverEntry], {} as IntersectionObserver);
      vi.advanceTimersByTime(HIDDEN_GRACE_MS + 500);
    });
    expect(latestVisible).toBe(true);

    // Leaving the 400px far zone tears down after HIDDEN_GRACE_MS while keeping remembered height.
    await act(async () => {
      observers[1]!.cb([{ isIntersecting: false, target: el } as unknown as IntersectionObserverEntry], {} as IntersectionObserver);
      vi.advanceTimersByTime(HIDDEN_GRACE_MS);
    });
    expect(latestVisible).toBe(false);
    expect(rememberedCardHeight("conv:card:chart:1")).toBe(678);
  });
});
