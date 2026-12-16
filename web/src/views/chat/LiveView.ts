import { lazy } from "react";

// One boundary type for all three call sites. Once the header is visible the first
// expansion and queue update already have their renderer, without another fallback.
export const LiveView = lazy(() => import("./LiveHeader"));
