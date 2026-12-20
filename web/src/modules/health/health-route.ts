import type { Route } from "../../lib/router";

/** The health page's address (docs/web/web.md "Modules"): `/health`, `/health/new`, `/health/records`, `/health/<id>`. */
export function healthRoute({ sid, fresh, records }: { sid?: string; fresh?: boolean; records?: boolean } = {}): Route {
  return { name: "module", module: "health", base: "health", path: records ? ["records"] : sid ? [sid] : fresh ? ["new"] : [] };
}
