// Reserve the gutter synchronously, including in empty chats. Only a chat with a precise
// pointer and inputs to navigate needs the interactive rail.
import { type ComponentType, useEffect, useLayoutEffect, useState } from "react";
import { reportBoundary } from "../../lib/error-reports";
import { lineParent, type NavRailTick } from "../../lib/nav-rail";
import { useMedia } from "../../lib/viewport";
import { NAV_RAIL_METRICS as M } from "../../ui/nav-rail-metrics";

/** Synchronously writes `--chat-nav-clearance` before paint so empty->first-message transitions never shift horizontally. */
export function syncNavClearance(scroller: HTMLElement | null, fine: boolean) {
  if (!scroller) return;
  if (!fine) {
    scroller.style.removeProperty("--chat-nav-clearance");
    return;
  }
  const content = lineParent(scroller);
  // Wide chats already have a margin. Add only the missing clearance, keeping that column centered.
  const margin = Math.max(0, (scroller.clientWidth - content.clientWidth) / 2);
  const clearance = `${Math.max(0, M.width + M.edgeGap + M.endInset - margin)}px`;
  if (scroller.style.getPropertyValue("--chat-nav-clearance") !== clearance) {
    scroller.style.setProperty("--chat-nav-clearance", clearance);
  }
}

export interface NavRailProps {
  ticks: NavRailTick[];
  total?: number;
  scroller: HTMLDivElement | null;
  onWheelScroll?: (dy: number) => void;
  onJump: (id: string) => void | Promise<void>;
  reset: string;
}

export function NavRail(props: NavRailProps) {
  const { scroller, ticks } = props;
  // Layout follows attached pointers. A mouse event promoted for keyboard
  // shortcuts must not suddenly add a rail and reflow a touch-only transcript.
  const fine = useMedia("(any-pointer: fine)");
  useLayoutEffect(() => {
    if (!scroller) return;
    syncNavClearance(scroller, fine);
    if (!fine || typeof ResizeObserver === "undefined") {
      return () => { scroller.style.removeProperty("--chat-nav-clearance"); };
    }
    const content = lineParent(scroller);
    const onResize = () => syncNavClearance(scroller, true);
    const resize = new ResizeObserver(onResize);
    resize.observe(scroller);
    if (content !== scroller) resize.observe(content);
    return () => {
      resize.disconnect();
      scroller.style.removeProperty("--chat-nav-clearance");
    };
  }, [scroller, fine]);

  // Keep the transcript usable even if the optional chunk is unavailable during an update.
  const [Marks, setMarks] = useState<ComponentType<NavRailProps>>();
  const enabled = fine && ticks.length > 0;
  useEffect(() => {
    if (!enabled || Marks) return;
    let live = true;
    void import("./NavRailMarks").then(
      (m) => { if (live) setMarks(() => m.NavRailMarks); },
      (error) => { if (live) reportBoundary(error, "chat_nav_rail", true); },
    );
    return () => { live = false; };
  }, [enabled, Marks, props.reset]);
  return enabled && Marks ? <Marks {...props} /> : null;
}
