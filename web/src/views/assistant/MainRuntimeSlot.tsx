import { lazy, Suspense } from "react";

// Keep the execution query and tooltip out of the shared startup bundle.
const Badge = lazy(() => import("./MainRuntimeBadge").then((m) => ({ default: m.MainRuntimeBadge })));

export function MainRuntimeSlot(props: { sid?: string; starting?: boolean }) {
  return (
    <div data-main-runtime-slot className="h-7 shrink-0">
      <Suspense fallback={<div aria-hidden className="h-7 shrink-0" />}>
        <Badge {...props} />
      </Suspense>
    </div>
  );
}
