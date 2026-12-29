import { createContext } from "react";
import type { UITabs } from "../../lib/extension-ui";

export type PrimaryExtensionTabs = {
  tabs: UITabs;
  value: string;
  busy?: string;
  disabled?: boolean;
  onChoose: (value: string) => void;
};

export type MergedTabsBridge = {
  hideTabs: true;
  reportTabs: (next: PrimaryExtensionTabs | null) => void;
};

/**
 * Allows a merged extension page host (e.g. 家 merging Home Assistant + 亲邻开门) to lift the primary extension's
 * top-level tabs into a single unified tab bar alongside the companion extension tab, without duplicating tab bars
 * or breaking either extension's isolation boundary.
 */
export const MergedTabsContext = createContext<MergedTabsBridge | null>(null);
