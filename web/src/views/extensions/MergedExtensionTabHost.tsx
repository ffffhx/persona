import { useCallback, useEffect, useMemo, useState, type ComponentType, type ReactNode } from "react";
import type { UIPlace, UIPush } from "../../lib/extension-ui";
import { cx, Spinner } from "../../ui/atoms";
import { Tabs as SharedTabs, type TabItem } from "../../ui/Tabs";
import { navIcon } from "./ExtensionSlots";
import { MergedTabsContext, type MergedTabsBridge, type PrimaryExtensionTabs } from "./merged-tabs-context";

const FALLBACK_PRIMARY_TAB = "__merged_primary__";
const COMPANION_TAB_ID = "__merged_companion__";

// Remember active pane per merged page across in-page header refresh clicks.
const lastCompanionActive = new Map<string, boolean>();

export function resetMergedTabMemory() {
  lastCompanionActive.clear();
}

function wantsCompanionInitially(pageKey: string, companionExtension: string, companionUi: string, routeState?: string): boolean {
  const targets = new Set([companionExtension, companionUi, `${companionExtension}/${companionUi}`]);
  const check = (raw: string | undefined | null) => {
    if (!raw) return false;
    const params = new URLSearchParams(raw.startsWith("?") ? raw.slice(1) : raw);
    const tab = params.get("tab")?.trim();
    return Boolean(tab && targets.has(tab));
  };
  if (check(routeState)) return true;
  if (typeof location !== "undefined" && check(location.search)) return true;
  return lastCompanionActive.get(pageKey) === true;
}

export interface MergedExtensionTabHostProps {
  extension: string;
  ui: string;
  title?: string;
  place?: Pick<UIPlace, "web_bundle" | "fallback_ui" | "icon" | "nav_icon_url">;
  companionPlace: UIPlace;
  manager?: string;
  setupOwner?: string;
  state?: string;
  bare?: boolean;
  remember?: boolean;
  missingView?: ReactNode;
  openPage?: (push: UIPush) => boolean;
  onTitle?: (title?: string) => void;
  onFullViewport?: (active: boolean) => void;
  renderExtension: ComponentType<Record<string, unknown>>;
}

export function MergedExtensionTabHost({
  extension,
  ui,
  title,
  place,
  companionPlace,
  manager,
  setupOwner,
  state,
  bare,
  remember,
  missingView,
  openPage,
  onTitle,
  onFullViewport,
  renderExtension: RenderExtension,
}: MergedExtensionTabHostProps) {
  const pageKey = `${extension}/${ui}`;
  const primaryLabel = title || ui;
  const initialCompanion = wantsCompanionInitially(pageKey, companionPlace.extension, companionPlace.id, state);
  const [activeCompanion, setActiveCompanion] = useState(initialCompanion);
  const [companionMounted, setCompanionMounted] = useState(initialCompanion);
  const [primaryTabs, setPrimaryTabs] = useState<PrimaryExtensionTabs | null>(null);
  const [primaryWide, setPrimaryWide] = useState(false);
  const [companionFullViewport, setCompanionFullViewport] = useState(false);

  useEffect(() => {
    lastCompanionActive.set(pageKey, activeCompanion);
  }, [pageKey, activeCompanion]);

  useEffect(() => {
    onFullViewport?.(true);
    return () => onFullViewport?.(false);
  }, [onFullViewport]);

  const reportTabs = useCallback((next: PrimaryExtensionTabs | null) => {
    setPrimaryTabs((prev) => {
      if (prev === next) return prev;
      if (
        prev &&
        next &&
        prev.value === next.value &&
        prev.busy === next.busy &&
        prev.disabled === next.disabled &&
        prev.tabs === next.tabs
      ) {
        return prev;
      }
      return next;
    });
  }, []);

  const bridge = useMemo<MergedTabsBridge>(() => ({ hideTabs: true, reportTabs }), [reportTabs]);

  const tabItems = useMemo<TabItem<string>[]>(() => {
    const primaryItems: TabItem<string>[] = primaryTabs?.tabs.items.length
      ? primaryTabs.tabs.items.map((it) => {
          const on = !activeCompanion && it.value === primaryTabs.value;
          const isBusy = Boolean(primaryTabs.busy && primaryTabs.busy === primaryTabs.tabs.action.id && on);
          return {
            id: it.value,
            label: it.title || it.value,
            disabled: Boolean((primaryTabs.disabled || primaryTabs.busy) && !activeCompanion && !on),
            trailing: (it.badge || isBusy) ? (
              <>
                {it.badge && (
                  <span className="rounded-full bg-field px-1.5 text-[length:var(--extension-meta-size)] leading-[18px] font-medium text-ink-2 tabular-nums">
                    {it.badge}
                  </span>
                )}
                {isBusy && <Spinner size={10} />}
              </>
            ) : undefined,
          };
        })
      : [{ id: FALLBACK_PRIMARY_TAB, label: primaryLabel }];

    return [
      ...primaryItems,
      {
        id: COMPANION_TAB_ID,
        label: companionPlace.title || companionPlace.id,
        icon: navIcon(companionPlace.icon),
        testId: `merged-tab-${companionPlace.extension}`,
      },
    ];
  }, [primaryTabs, activeCompanion, primaryLabel, companionPlace]);

  const activeTabValue = activeCompanion
    ? COMPANION_TAB_ID
    : (primaryTabs?.tabs.items.length ? primaryTabs.value : FALLBACK_PRIMARY_TAB);

  const handleTabChange = useCallback((nextId: string) => {
    if (nextId === COMPANION_TAB_ID) {
      setCompanionMounted(true);
      setActiveCompanion(true);
      return;
    }
    setActiveCompanion(false);
    if (nextId !== FALLBACK_PRIMARY_TAB && primaryTabs && nextId !== primaryTabs.value) {
      primaryTabs.onChoose(nextId);
    }
  }, [primaryTabs]);

  return (
    <div
      className="flex min-h-0 w-full flex-1 flex-col overflow-hidden"
      data-merged-extension-host={`${extension}/${ui}+${companionPlace.extension}/${companionPlace.id}`}
    >
      <div className="w-full shrink-0 bg-page" data-merged-extension-tabs="">
        <div className={cx("mx-auto w-full px-4 pt-4 sm:px-8", !activeCompanion && primaryWide ? "max-w-[1680px]" : "max-w-[880px]")}>
          <SharedTabs
            label={primaryTabs?.tabs.name || primaryLabel}
            value={activeTabValue}
            onChange={handleTabChange}
            items={tabItems}
          />
        </div>
      </div>

      <div
        data-merged-pane="primary"
        className={cx("min-h-0 flex-1 overflow-y-auto", activeCompanion && "hidden")}
      >
        <div className={cx("mx-auto flex w-full flex-col px-4 pt-5 pb-6 sm:px-8", primaryWide ? "max-w-[1680px]" : "max-w-[880px]")}>
          <MergedTabsContext.Provider value={bridge}>
            <RenderExtension
              manager={manager}
              setupOwner={setupOwner}
              extension={extension}
              ui={ui}
              title={title}
              bare={bare}
              state={initialCompanion ? undefined : state}
              webBundlePlace={place}
              missingView={missingView}
              onWide={setPrimaryWide}
              remember={remember}
              openPage={openPage}
              onTitle={onTitle}
              skipMergedCompanion
            />
          </MergedTabsContext.Provider>
        </div>
      </div>

      {companionMounted && (
        <div
          data-merged-pane="companion"
          data-merged-companion={`${companionPlace.extension}/${companionPlace.id}`}
          className={cx(
            "min-h-0 w-full flex-1 flex-col",
            activeCompanion ? "flex" : "hidden",
            companionFullViewport ? "mt-2 overflow-hidden border-t border-line" : "overflow-y-auto",
          )}
        >
          <div
            className={cx(
              "flex flex-col",
              companionFullViewport ? "min-h-0 w-full flex-1" : "mx-auto w-full max-w-[880px] px-4 py-6 sm:px-8",
            )}
          >
            <RenderExtension
              manager={manager}
              setupOwner={setupOwner}
              extension={companionPlace.extension}
              ui={companionPlace.id}
              title={companionPlace.title || companionPlace.id}
              bare
              webBundlePlace={companionPlace}
              missingView={missingView}
              onFullViewport={setCompanionFullViewport}
              remember={remember}
              openPage={openPage}
              skipMergedCompanion
            />
          </div>
        </div>
      )}
    </div>
  );
}
