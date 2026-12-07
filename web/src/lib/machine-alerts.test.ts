// The Machines page's alert model (#8037): which alerts a computer has, worst first; none for a computer the card
// explains itself (pending, never connected, its assistant offline); the cards' order (the apps' MachineConcern);
// and how far apart two builds are.
import { describe, expect, it } from "vitest";
import { alertLabel, buildGap, buildTime, concernOf, gapText, launcherFailing, launcherFailingAt, machineAlerts, offlineReason, orderMachines, worst, type MachineAlert } from "./machine-alerts";
import type { Machine, MachineMetrics } from "./types";

const GB = 1024 ** 3;
const machine = (over: Partial<Machine> = {}): Machine => ({ id: "m", name: "Studio", online: true, system: { cores: 8, memory: 16 * GB }, ...over });
const metrics = (latest: NonNullable<MachineMetrics["latest"]>, over: Partial<MachineMetrics> = {}): MachineMetrics => ({ machine_id: "m", online: true, points: [], latest, ...over });
const kinds = (a: MachineAlert[]) => a.map((x) => `${x.kind}:${x.severity}`);

describe("machineAlerts", () => {
  it("has none for a healthy computer", () => {
    expect(machineAlerts({ machine: machine(), metrics: metrics({ t: 1, cpu: 20, mem_used: 4 * GB, mem_total: 16 * GB, disk_used: 10, disk_total: 100, load: 2 }) })).toEqual([]);
  });

  it("reads the thresholds of docs/server/machines.md, at and over each line", () => {
    const at = (latest: NonNullable<MachineMetrics["latest"]>) => kinds(machineAlerts({ machine: machine(), metrics: metrics(latest) }));
    expect(at({ t: 1, cpu: 74.9 })).toEqual([]);
    expect(at({ t: 1, cpu: 75 })).toEqual(["cpu:warning"]);
    expect(at({ t: 1, cpu: 90 })).toEqual(["cpu:critical"]);
    expect(at({ t: 1, mem_used: 12.8 * GB, mem_total: 16 * GB })).toEqual(["memory:warning"]);
    expect(at({ t: 1, mem_used: 14.4 * GB, mem_total: 16 * GB })).toEqual(["memory:critical"]);
    expect(at({ t: 1, disk_used: 80, disk_total: 100 })).toEqual(["disk:warning"]);
    expect(at({ t: 1, disk_used: 95, disk_total: 100 })).toEqual(["disk:critical"]);
    // load per core: 8 cores, 8 is 1× (warning), 16 is 2× (critical)
    expect(at({ t: 1, load: 7.9 })).toEqual([]);
    expect(at({ t: 1, load: 8 })).toEqual(["load:warning"]);
    expect(at({ t: 1, load: 16 })).toEqual(["load:critical"]);
  });

  it("takes the memory total from the sample, then the metrics' system, then the machine's", () => {
    const a = machineAlerts({ machine: machine({ system: { memory: 100 } }), metrics: metrics({ t: 1, mem_used: 95 }) });
    expect(kinds(a)).toEqual(["memory:critical"]);
    expect(a[0].value).toBe(95);
  });

  it("puts the worst first: critical, warning, info, then by kind", () => {
    const a = machineAlerts({
      machine: machine({ node_mismatch: true }),
      metrics: metrics({ t: 1, cpu: 80, mem_used: 15 * GB, mem_total: 16 * GB, disk_used: 85, disk_total: 100 }),
      launchers: 2,
    });
    expect(kinds(a)).toEqual(["memory:critical", "disk:warning", "cpu:warning", "launcher:warning", "mismatch:info"]);
    expect(a.find((x) => x.kind === "launcher")?.count).toBe(2);
    expect(worst(a)).toBe("critical");
  });

  it("gives an offline computer its reason and no metric alerts", () => {
    const m = machine({ online: false, error: "ssh: connect to host nas port 22: Operation timed out" });
    const a = machineAlerts({ machine: m, metrics: metrics({ t: 1, cpu: 99 }, { online: false }) });
    expect(a).toEqual([{ kind: "offline", severity: "critical", reason: "timeout" }]);
    expect(offlineReason(machine({ online: false, error_code: "node_service_down", error: "timed out" }))).toBe("node_service_down");
    expect(offlineReason(machine({ online: false, error: "something else" }))).toBe("unknown");
  });

  it("has none for a computer the card explains itself", () => {
    expect(machineAlerts({ machine: machine({ trust: "pending", online: false }) })).toEqual([]);
    expect(machineAlerts({ machine: machine({ online: false, error_code: "never_connected" }) })).toEqual([]);
    expect(machineAlerts({ machine: machine({ online: false, error: "timed out" }), managerOffline: true })).toEqual([]);
  });

  it("does not call a planned restart offline, and says a failed update", () => {
    expect(machineAlerts({ machine: machine({ online: false, deploy_phase: "restarting", deploying: true, node_mismatch: true }) })).toEqual([{ kind: "mismatch", severity: "info", busy: true }]);
    expect(kinds(machineAlerts({ machine: machine({ node_mismatch: true, deploy_error: "copy failed" }) }))).toEqual(["deploy_failed:warning"]);
  });

  it("labels each alert with its number, and an offline card's chip with what it opens", () => {
    expect(alertLabel({ kind: "memory", severity: "critical", value: 95.2 })).toBe("内存紧张 · 95%");
    expect(alertLabel({ kind: "launcher", severity: "warning", count: 2 })).toBe("启动器异常 · 2");
    expect(alertLabel({ kind: "load", severity: "warning", value: 1.24 })).toBe("负载偏高 · 每核 1.2");
    expect(alertLabel({ kind: "offline", severity: "critical" })).toBe("离线");
    expect(alertLabel({ kind: "offline", severity: "critical" }, true)).toBe("离线 · 排查");
  });
});

describe("the cards' order", () => {
  const list = [
    machine({ id: "ok", name: "ok" }),
    machine({ id: "mismatch", node_mismatch: true }),
    machine({ id: "needs" }),
    machine({ id: "warn" }),
    machine({ id: "crit" }),
    machine({ id: "off", online: false, error: "timed out" }),
    machine({ id: "pending", trust: "pending" }),
    machine({ id: "ok2" }),
  ];
  const alertsOf: Record<string, MachineAlert[]> = {
    warn: [{ kind: "disk", severity: "warning" }],
    crit: [{ kind: "memory", severity: "critical" }],
    mismatch: [{ kind: "mismatch", severity: "info" }],
  };
  const concern = (m: Machine) => concernOf(m, alertsOf[m.id] ?? [], m.id === "needs" ? 1 : 0);

  it("follows MachineConcern: pending, offline, critical, warning, needs you, mismatch, then the rest in the hub's order", () => {
    expect(orderMachines(list, concern).map((m) => m.id)).toEqual(["pending", "off", "crit", "warn", "needs", "mismatch", "ok", "ok2"]);
  });

  it("keeps the same array when nothing moves", () => {
    const calm = [machine({ id: "a" }), machine({ id: "b" })];
    expect(orderMachines(calm, () => null)).toBe(calm);
  });
});

describe("builds", () => {
  it("reads a build's time off its name", () => {
    expect(buildTime("v0.9.0-14-g1a2b3c4-202611141020")).toBe(Date.UTC(2026, 10, 14, 10, 20));
    expect(buildTime("abc1234-dirty-202611010900")).toBe(Date.UTC(2026, 10, 1, 9, 0));
    expect(buildTime("mock")).toBeUndefined();
    expect(buildTime(undefined)).toBeUndefined();
  });

  it("says how far apart two builds are", () => {
    const gap = buildGap("v1-202611141020", "v1-202611110815");
    expect(gap).toBe(Date.UTC(2026, 10, 14, 10, 20) - Date.UTC(2026, 10, 11, 8, 15));
    expect(gapText(gap!)).toBe("3 天");
    expect(gapText(-5 * 3600_000)).toBe("5 小时");
    expect(gapText(10_000)).toBe("1 分钟");
    expect(buildGap("dev", "v1-202611110815")).toBeUndefined();
  });
});

describe("launcherFailing", () => {
  const now = Date.UTC(2026, 11, 7, 13, 0, 0);

  it("ignores usage_limit failures whose resets_at has already passed", () => {
    expect(launcherFailingAt({
      state: "failing",
      kind: "usage_limit",
      checked_at: new Date(now - 5 * 24 * 3600_000).toISOString(),
      resets_at: new Date(now - 4 * 24 * 3600_000).toISOString(),
    }, now)).toBe(false);
    expect(launcherFailingAt({
      state: "failing",
      kind: "usage_limit",
      checked_at: new Date(now - 3600_000).toISOString(),
      resets_at: new Date(now + 2 * 3600_000).toISOString(),
    }, now)).toBe(true);
  });

  it("honors future family limit_resets and ignores stale non-limit failures older than 6h", () => {
    expect(launcherFailingAt({
      state: "failing",
      kind: "usage_limit",
      checked_at: new Date(now - 10 * 3600_000).toISOString(),
      limit_resets: { opus: new Date(now + 3600_000).toISOString() },
    }, now)).toBe(true);
    expect(launcherFailingAt({
      state: "failing",
      kind: "other",
      checked_at: new Date(now - 7 * 3600_000).toISOString(),
    }, now)).toBe(false);
    expect(launcherFailingAt({
      state: "blocked",
      kind: "auth",
      checked_at: new Date(now - 2 * 3600_000).toISOString(),
    }, now)).toBe(true);
  });

  it("keeps backward compatibility without checked_at and works with Array.filter", () => {
    const records = [{ state: "ok" }, { state: "failing" }, { state: "blocked" }];
    expect(records.filter(launcherFailing)).toEqual([{ state: "failing" }, { state: "blocked" }]);
  });
});
