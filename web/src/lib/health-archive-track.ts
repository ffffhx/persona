// The built-in Health track is older than the optional tracks API. Its archive must not turn into "space not found"
// on a hub that answers 404 there. Loaded with the archive's own pages, never the first screen (#13403).
import type { Track } from "./tracks";
import { HEALTH_TRACK } from "./health-archive";

/** The built-in Health track the read-only archive draws when the hub has no tracks list. */
export function healthArchiveTrack(): Track {
  return {
    slug: HEALTH_TRACK,
    kind: "health",
    title: "Health",
    icon: "heart",
    description: "",
    default_categories: ["health"],
    template: "health",
    builtin: true,
    archived: false,
    revision: 0,
    config: {
      schema: 1,
      template: "health",
      context: "track",
      default_categories: ["health"],
      tag_focus: [],
      rhythms: [],
      attention: { push_cap: "P0", deep_default: "quick", enter_mode: "none" },
      supervision: "none",
      usage: [],
      assembly: "track",
      capture_target: true,
      channels: [],
      sidebar: { group: "spaces" },
    },
  };
}
