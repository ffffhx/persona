import { flushSync } from "react-dom";

export type WatchSegment = (row: HTMLElement, setHeight: (height: number) => void) => () => void;

export interface SegmentWindow {
  watch: WatchSegment;
  reveal: (row?: Element | null) => void;
}

// Keep the line and section as permanent scroll/search anchors. Only the
// expensive contents of distant, finished turns can leave the DOM.
export function segmentWindow(root: HTMLElement, signal: AbortSignal, setWindow: (next?: SegmentWindow) => void) {
  if (signal.aborted || typeof IntersectionObserver === "undefined") return;
  const rows = new Map<HTMLElement, (height: number) => void>();
  const hidden = new Set<HTMLElement>();
  const margin = 1800;
  const restore = (row: HTMLElement) => {
    if (hidden.delete(row)) rows.get(row)?.(0);
  };
  const observer = new IntersectionObserver(entries => {
    const viewport = root.getBoundingClientRect();
    for (const entry of entries) {
      const row = entry.target as HTMLElement;
      if (entry.isIntersecting) {
        restore(row);
        continue;
      }
      if (!rows.has(row) || hidden.has(row) || row.matches(":focus-within, [data-search-hit]") ||
          row.querySelector('[aria-expanded="true"], [aria-modal="true"], [data-search-hit], details[open], video, audio')) continue;
      const selection = window.getSelection();
      if (selection && !selection.isCollapsed && selection.containsNode(row, true)) continue;
      // A jump may have overtaken this notification. Read the current box
      // (including content-visibility's remembered height) before parking it.
      const rect = row.getBoundingClientRect();
      if (!rect.height || (rect.bottom >= viewport.top - margin && rect.top <= viewport.bottom + margin)) continue;
      hidden.add(row);
      rows.get(row)?.(rect.height);
    }
  }, { root, rootMargin: margin + "px 0px" });

  // A scrollbar drag can skip the whole overscan in one frame. Scroll
  // events precede paint, whereas intersection notifications may follow it.
  let top = root.scrollTop;
  const jump = () => {
    const distance = Math.abs(root.scrollTop - top);
    top = root.scrollTop;
    if (distance < margin / 2 || !hidden.size) return;
    const viewport = root.getBoundingClientRect();
    const near: HTMLElement[] = [];
    // Rows are in document order, including after prepending earlier pages.
    const all = root.querySelectorAll<HTMLElement>("section[data-segment]");
    let start = 0, end = all.length;
    while (start < end) {
      const mid = (start + end) >>> 1;
      if (all[mid].getBoundingClientRect().bottom < viewport.top - margin / 2) start = mid + 1;
      else end = mid;
    }
    for (let i = start; i < all.length; i++) {
      if (all[i].getBoundingClientRect().top > viewport.bottom + margin / 2) break;
      if (hidden.has(all[i])) near.push(all[i]);
    }
    if (near.length) flushSync(() => near.forEach(restore));
  };
  root.addEventListener("scroll", jump, { passive: true, signal });
  const watch: WatchSegment = (row, setHeight) => {
    rows.set(row, setHeight);
    observer.observe(row);
    return () => {
      observer.unobserve(row);
      hidden.delete(row);
      rows.delete(row);
    };
  };
  setWindow({ watch, reveal: row => { if (row instanceof HTMLElement) restore(row); } });
  signal.addEventListener("abort", () => {
    observer.disconnect();
    setWindow(undefined);
  }, { once: true });
}
