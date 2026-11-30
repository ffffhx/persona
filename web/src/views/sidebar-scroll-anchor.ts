// A paged list can apply part of a size correction while the user is also scrolling.
// Record what the shared scroller actually moved (a write can be clamped).
const virtualScroll = new WeakMap<Element, number>();
export function recordSidebarSizeAdjustment(list: Element, delta: number) {
  virtualScroll.set(list, (virtualScroll.get(list) ?? 0) + delta);
}

const rowAttributes = ["data-sidebar-row-key", "data-tree-branch-row", "data-needs-row", "data-task-slot",
  "data-parked-task-row", "data-running-agent", "data-tray-entry", "data-own-ask", "href"];
const rowSelector = rowAttributes.map((name) => `[${name}]`).join(",");
type Sample = { element: Element; attribute?: string; id: string | null; top: number; bottom: number };

/** Keep content coordinates across scroll events. Screen coordinates alone include both
 * the reader's movement and any layout/virtualizer correction made in the same frame. */
export function sidebarScrollAnchor(list: HTMLElement) {
  let rows: Sample[] = [];
  let pageRows: Sample[] = [];
  let previousTop = list.scrollTop;
  let atBottom = false;

  function rowFor(hit: Element | null | undefined) {
    if (!hit || !list.contains(hit) || hit.closest("[data-sidebar-sticky], [inert]")) return;
    const heading = hit.closest("[data-sidebar-group-heading]");
    if (heading && heading.parentElement && heading.getBoundingClientRect().top > heading.parentElement.getBoundingClientRect().top + 1) return;
    // Scrolling inside a task tray moves its children within the tray only.
    const tray = hit.closest<HTMLElement>("[data-tray-list]");
    return tray && tray.scrollHeight > tray.clientHeight ? tray
      : hit.closest(rowSelector) ?? heading ?? hit.closest("button");
  }

  function sample(element: Element, origin: number) {
    const rect = element.getBoundingClientRect();
    const attribute = rowAttributes.find(name => element.hasAttribute(name));
    return { element, attribute, id: attribute ? element.getAttribute(attribute) : null,
      top: rect.top - origin, bottom: rect.bottom - origin };
  }

  function capture(allowRoundedBottom = true) {
    rows = [];
    pageRows = [];
    virtualScroll.delete(list);
    previousTop = list.scrollTop;
    const max = list.scrollHeight - list.clientHeight;
    // scrollHeight and clientHeight are rounded, while scrollTop can be fractional.
    atBottom = previousTop > 0 && (previousTop >= max || (allowRoundedBottom && previousTop > max - 1));
    if (previousTop > 0) {
      const box = list.getBoundingClientRect();
      const hit = (y: number) => rowFor(document.elementFromPoint?.(box.left + box.width / 2, y));
      for (const fraction of [0.25, 0.5, 0.75]) {
        const y = box.top + box.height * fraction;
        // Adjacent pixels can hit the rows on either side of a tree's 1px gap.
        const element = hit(y) ?? hit(y + 1) ?? hit(y - 1);
        if (element && !rows.some(row => row.element === element)) rows.push(sample(element, box.top - previousTop));
      }
    }
    list.style.overflowAnchor = rows.length || atBottom ? "none" : "";
  }

  // Page keys can replace every visible row before the next frame. Take the
  // neighbouring page's mounted rows before the browser performs the key action.
  function samplePage(direction: number) {
    const edge = direction < 0 ? rows[0] : rows.at(-1);
    if (!edge || !list.contains(edge.element)) return;
    const walker = document.createTreeWalker(list, NodeFilter.SHOW_ELEMENT);
    walker.currentNode = edge.element;
    const box = list.getBoundingClientRect();
    const top = list.scrollTop;
    const pageEdge = direction < 0 ? top - box.height : top + 2 * box.height;
    pageRows = [];
    const next = () => direction < 0 ? walker.previousNode() : walker.nextNode();
    for (let node = next(); node; node = next()) {
      const element = node as Element;
      if (!element.matches(rowSelector) || rowFor(element) !== element) continue;
      const row = sample(element, box.top - top);
      if (row.bottom <= row.top) continue;
      if (direction < 0 ? row.bottom <= pageEdge : row.top >= pageEdge) break;
      if (!rows.some(old => old.element === element)) pageRows.push(row);
    }
  }

  function displacement(sample: Sample, origin: number) {
    const { element, attribute, id } = sample;
    const visible = (el: Element) => !el.closest("[inert]") && el.getClientRects().length > 0;
    if (list.contains(element) && (!attribute || element.getAttribute(attribute) === id) && visible(element))
      return element.getBoundingClientRect().top - origin - sample.top;
    if (!attribute) return;
    // Only search on remount. A session can also occur in another group. Prefer
    // the live occurrence nearest the one that was sampled.
    let nearest: number | undefined;
    for (const row of list.querySelectorAll(`[${attribute}]`)) {
      if (row.getAttribute(attribute) !== id || !visible(row)) continue;
      const shift = row.getBoundingClientRect().top - origin - sample.top;
      if (nearest === undefined || Math.abs(shift) < Math.abs(nearest)) nearest = shift;
    }
    return nearest;
  }

  function restore(readerMoved: boolean) {
    const top = list.scrollTop;
    const max = list.scrollHeight - list.clientHeight;
    const adjusted = virtualScroll.get(list) ?? 0;
    const readerTop = top - adjusted;
    const stayedAtBottom = atBottom && readerTop >= Math.min(previousTop, max);
    if (stayedAtBottom && top > 0) {
      if (top < max) list.scrollTop = max;
    } else if (rows.length && top > 0) {
      const origin = list.getBoundingClientRect().top - top;
      // An old row outside the reader's new viewport says nothing about whether
      // an insertion was above or below the rows the reader just scrolled to.
      const viewportEnd = readerTop + list.clientHeight;
      const relevant = readerMoved ? rows.concat(pageRows).filter(row => row.bottom > readerTop && row.top < viewportEnd) : rows;
      const shifts = relevant.map(row => displacement(row, origin))
        .filter((s): s is number => s !== undefined).sort((a, b) => a - b);
      // One reordered outlier shouldn't displace its neighbours.
      const shift = shifts.length === 2
        ? shifts.reduce((a, b) => Math.abs(a) <= Math.abs(b) ? a : b)
        : shifts[Math.floor(shifts.length / 2)];
      if (shift !== undefined) {
        // Without a gesture a co-directional offset may already account for part
        // (or all) of the layout change. An opposite movement belongs to the reader.
        const moved = top - previousTop;
        const applied = readerMoved || virtualScroll.has(list) ? adjusted
          : Math.sign(shift) * Math.max(0, Math.min(Math.abs(shift), Math.sign(shift) * moved));
        if (Math.abs(shift - applied) >= 1) list.scrollTop += shift - applied;
      }
    }
    capture(stayedAtBottom || readerTop > previousTop);
  }

  function clear() {
    rows = [];
    pageRows = [];
    atBottom = false;
    virtualScroll.delete(list);
    list.style.overflowAnchor = "";
  }
  return { capture, samplePage, restore, clear };
}
