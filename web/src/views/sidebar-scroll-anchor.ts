// A paged list can apply part of a size correction while the user is also scrolling.
// Record what the shared scroller actually moved (a write can be clamped).
const virtualScroll = new WeakMap<Element, number>();
export function recordSidebarSizeAdjustment(list: Element, delta: number) {
  virtualScroll.set(list, (virtualScroll.get(list) ?? 0) + delta);
}

const rowAttributes = ["data-sidebar-row-key", "data-tree-branch-row", "data-needs-row", "data-task-slot",
  "data-parked-task-row", "data-running-agent", "data-tray-entry", "data-own-ask", "href"];
const rowSelector = rowAttributes.map((name) => `[${name}]`).join(",");
type Sample = { element: Element; attribute?: string; id: string | null; top: number };

/** Keep content coordinates across scroll events. Screen coordinates alone include both
 * the reader's movement and any layout/virtualizer correction made in the same frame. */
export function sidebarScrollAnchor(list: HTMLElement) {
  let rows: Sample[] = [];
  let previousTop = list.scrollTop;
  let atBottom = false;

  function capture() {
    rows = [];
    virtualScroll.delete(list);
    previousTop = list.scrollTop;
    const max = list.scrollHeight - list.clientHeight;
    // At zero, including a list which hasn't filled the viewport yet, keep the top.
    atBottom = previousTop > 0 && previousTop >= max - 1;
    if (previousTop > 0) {
      const box = list.getBoundingClientRect();
      for (const fraction of [0.25, 0.5, 0.75]) {
        const hit = document.elementFromPoint?.(box.left + box.width / 2, box.top + box.height * fraction);
        if (!hit || !list.contains(hit) || hit.closest("[data-sidebar-sticky], [inert]")) continue;
        const heading = hit.closest("[data-sidebar-group-heading]");
        if (heading && heading.parentElement && heading.getBoundingClientRect().top > heading.parentElement.getBoundingClientRect().top + 1) continue;
        // Scrolling inside a task tray moves its children within the tray only.
        const tray = hit.closest<HTMLElement>("[data-tray-list]");
        const element = tray && tray.scrollHeight > tray.clientHeight ? tray
          : hit.closest(rowSelector) ?? heading ?? hit.closest("button");
        if (!element || rows.some(sample => sample.element === element)) continue;
        const attribute = rowAttributes.find(name => element.hasAttribute(name));
        rows.push({ element, attribute, id: attribute ? element.getAttribute(attribute) : null,
          top: element.getBoundingClientRect().top - box.top + previousTop });
      }
    }
    list.style.overflowAnchor = rows.length || atBottom ? "none" : "";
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
    if (atBottom && top > 0 && top - adjusted >= Math.min(previousTop, max) - 1) {
      if (top < max) list.scrollTop = max;
    } else if (rows.length && top > 0) {
      const origin = list.getBoundingClientRect().top - top;
      const shifts = rows.map(row => displacement(row, origin))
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
    capture();
  }

  function clear() {
    rows = [];
    atBottom = false;
    virtualScroll.delete(list);
    list.style.overflowAnchor = "";
  }
  return { capture, restore, clear };
}
