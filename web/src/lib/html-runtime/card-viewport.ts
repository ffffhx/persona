// Observe the chat scrollport itself so its clipping edge participates in both hysteresis margins.
import { useEffect, useLayoutEffect, useState, type RefObject } from "react";
import { HIDDEN_GRACE_MS } from "./limits";

const MAX_CACHED_HEIGHTS = 64;
const measuredHeights = new Map<string, number>();

export function rememberedCardHeight(cacheKey?: string): number | undefined {
  return cacheKey ? measuredHeights.get(cacheKey) : undefined;
}

export function useCardViewport(box: RefObject<HTMLDivElement | null>, measured: boolean, cacheKey?: string) {
  const [visible, setVisible] = useState(false);
  useLayoutEffect(() => {
    const el = box.current;
    const saved = cacheKey ? measuredHeights.get(cacheKey) : undefined;
    if (el && saved && !el.style.getPropertyValue("--card-measured-height")) {
      el.style.setProperty("--card-measured-height", `${saved}px`);
    }
  }, [box, cacheKey]);
  useEffect(() => {
    const el = box.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    const root = el.closest("[data-chat-scroll]");
    let hide: ReturnType<typeof setTimeout> | undefined;
    const near = new IntersectionObserver(
      ([entry]) => {
        if (entry?.isIntersecting) {
          clearTimeout(hide);
          setVisible(true);
        }
      },
      { root, rootMargin: "200px 0px" },
    );
    const far = new IntersectionObserver(
      ([entry]) => {
        clearTimeout(hide);
        if (entry && !entry.isIntersecting) {
          hide = setTimeout(() => setVisible(false), HIDDEN_GRACE_MS);
        }
      },
      { root, rootMargin: "400px 0px" },
    );
    near.observe(el);
    far.observe(el);
    return () => {
      clearTimeout(hide);
      near.disconnect();
      far.disconnect();
    };
  }, [box]);

  // Keep the fractional border-box, including toolbar and notices. Only a laid-out live
  // drawing can replace this value. Idle and loading shells consume it before paint.
  useLayoutEffect(() => {
    const el = box.current;
    if (!measured || !el) return;
    const remember = () => {
      const h = el.getBoundingClientRect().height;
      if (h > 0) {
        el.style.setProperty("--card-measured-height", `${h}px`);
        if (cacheKey) {
          if (measuredHeights.has(cacheKey)) measuredHeights.delete(cacheKey);
          else if (measuredHeights.size >= MAX_CACHED_HEIGHTS) {
            measuredHeights.delete(measuredHeights.keys().next().value!);
          }
          measuredHeights.set(cacheKey, h);
        }
      }
    };
    remember();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(remember);
    observer.observe(el, { box: "border-box" });
    return () => observer.disconnect();
  }, [box, measured, cacheKey]);
  return visible;
}
