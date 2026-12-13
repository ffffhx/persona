// Hub-wide feature switches shared across every browser:
// - Workflow board (#2475): off unless turned on (GET/PUT /workspace-board/settings, event workspace_board_settings).
// - Health tab: on unless turned off (GET/PUT /health/settings, event health_settings).
import { defaultKnown, fromDefaultManager, onDefaultManager } from "./manager-choice";
import { useSyncExternalStore } from "react";
import { api, ApiError } from "./api";
import { onHubEvent } from "./store";

export interface WorkspaceBoardSetting {
  /** null until the hub answered. */
  enabled: boolean | null;
  canWrite: boolean;
  /** Why the switch could not be read; unset once a read or a write answers. */
  error?: unknown;
}

export type HealthSetting = WorkspaceBoardSetting;

const toggles: { refresh: () => Promise<void> }[] = [];

function createHubToggle(path: string, eventType: string, defaultOn: boolean) {
  let state: WorkspaceBoardSetting = { enabled: null, canWrite: false };
  let loading: Promise<void> | null = null;
  let again = false;
  let rev = 0;
  const listeners = new Set<() => void>();

  const parseEnabled = (v?: boolean) => (defaultOn ? v !== false : v === true);

  function set(next: WorkspaceBoardSetting) {
    if (next.enabled === state.enabled && next.canWrite === state.canWrite && next.error === state.error) return;
    state = next;
    listeners.forEach((l) => l());
  }

  const get = (): WorkspaceBoardSetting => state;

  async function readSwitch(): Promise<void> {
    const mine = ++rev;
    try {
      const r = await api<{ enabled?: boolean; can_write?: boolean }>(path);
      if (mine === rev) set({ enabled: parseEnabled(r.enabled), canWrite: r.can_write === true });
    } catch (e) {
      if (mine !== rev) return;
      if (e instanceof ApiError && e.status === 404) set({ enabled: true, canWrite: false, error: e });
      else if (state.enabled === null) set({ ...state, error: e });
    }
  }

  function refresh(): Promise<void> {
    if (loading) {
      again = true;
      return loading;
    }
    loading = (async () => {
      try {
        do {
          again = false;
          await readSwitch();
        } while (again);
      } finally {
        loading = null;
      }
    })();
    return loading;
  }

  async function setEnabled(on: boolean): Promise<void> {
    const before = state;
    const mine = ++rev;
    set({ ...state, enabled: on });
    try {
      const r = await api<{ enabled?: boolean; can_write?: boolean }>(path, { method: "PUT", json: { enabled: on } });
      if (mine === rev) set({ enabled: parseEnabled(r.enabled), canWrite: r.can_write !== false });
    } catch (e) {
      if (mine === rev) set(before);
      throw e;
    }
  }

  onHubEvent(eventType, (e) => {
    if (typeof e.enabled !== "boolean" || !defaultKnown() || !fromDefaultManager(e)) return;
    rev++;
    set({ ...state, enabled: e.enabled });
    if (state.error !== undefined) void refresh();
  });

  const subscribe = (l: () => void) => {
    listeners.add(l);
    if (state.enabled === null) void refresh();
    return () => {
      listeners.delete(l);
    };
  };

  const use = (): WorkspaceBoardSetting & { retry: () => Promise<void> } => ({
    ...useSyncExternalStore(subscribe, get, get),
    retry: refresh,
  });

  function reset() {
    state = { enabled: null, canWrite: false };
    loading = null;
    again = false;
    rev = 0;
  }

  const toggle = { get, refresh, setEnabled, use, reset };
  toggles.push(toggle);
  return toggle;
}

onHubEvent("hello", () => toggles.forEach((x) => void x.refresh()));
onDefaultManager(() => toggles.forEach((x) => void x.refresh()));

const board = createHubToggle("/workspace-board/settings", "workspace_board_settings", false);
const health = createHubToggle("/health/settings", "health_settings", true);

export const getWorkspaceBoardSetting = board.get;
export const refreshWorkspaceBoardSetting = board.refresh;
export const setWorkspaceBoardEnabled = board.setEnabled;
export const useWorkspaceBoardSetting = board.use;
export const resetWorkspaceBoardSettingForTest = board.reset;

export const getHealthSetting = health.get;
export const refreshHealthSetting = health.refresh;
export const setHealthEnabled = health.setEnabled;
export const useHealthSetting = health.use;
export const resetHealthSettingForTest = health.reset;
