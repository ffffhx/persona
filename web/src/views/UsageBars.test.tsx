// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { onDraftEvent, type DraftEvent } from "../lib/drafts";
import { type UsageAccount } from "../lib/usage-windows";
import { UsageBars } from "./UsageBars";
import { UsagePopover } from "./UsagePopover";
import { unconnectedUsageProviders } from "./UsageUnconnected";

const NOW = new Date(2026, 10, 5, 10, 0, 0).getTime();
const H = 3600_000;
const iso = (ms: number) => new Date(NOW + ms).toISOString();
const account = (id: string, used5: number, used7: number, o: Partial<UsageAccount> = {}): UsageAccount => ({
  id,
  provider: "codex",
  name: `账号 ${id}`,
  sampled_at: iso(-12_000),
  windows: [
    { label: "5h", window_minutes: 300, used_percent: used5, resets_at: iso(3 * H) },
    { label: "7d", window_minutes: 10080, used_percent: used7, resets_at: iso(2 * 24 * H + 3 * H) },
  ],
  ...o,
});

describe("the sidebar's usage strip", () => {
  it("is not drawn without data", () => {
    expect(renderToStaticMarkup(<UsageBars accounts={[]} now={NOW} />)).toBe("");
    // all samples older than three days
    expect(renderToStaticMarkup(<UsageBars accounts={[account("a", 10, 10, { sampled_at: iso(-80 * H) })]} now={NOW} />)).toBe("");
  });
  it("shows every live window with remaining HP bars, color rules, and reset times", () => {
    const html = renderToStaticMarkup(<UsageBars accounts={[account("a", 10, 20), account("b", 85, 30), account("c", 42, 60)]} now={NOW} />);
    expect(html.match(/role="progressbar"/g)).toHaveLength(6);
    expect(html.match(/data-usage-window="5h"/g)).toHaveLength(3);
    expect(html.match(/data-usage-window="7d"/g)).toHaveLength(3);
    expect(html).toContain("账号 b");
    expect(html).toContain("账号 c");
    expect(html).toContain("账号 a");
    expect(html).toContain("剩 15%");
    expect(html).toContain("剩 70%");
    expect(html).toContain("剩 58%");
    expect(html).toContain("剩 40%");
    expect(html).toContain("剩 90%");
    expect(html).toContain("剩 80%");
    expect(html).toContain("13:00 重置");
    expect(html).toContain("2 天 3 小时后重置");
    expect(html).toMatch(/bg-red[^>]*style="width:15%/);
    expect(html).toMatch(/bg-orange[^>]*style="width:40%/);
    expect(html).toMatch(/bg-green[^>]*style="width:58%/);
    expect(html).toMatch(/bg-green[^>]*style="width:80%/);
    expect(html).not.toContain('aria-expanded=');
    expect(html).not.toContain("<button");
  });
  it("renders only the single real window for single-window accounts without faking 5h", () => {
    const codex: UsageAccount = {
      id: "codex-prolite",
      provider: "codex",
      name: "Codex Prolite",
      plan: "prolite",
      sampled_at: iso(-12_000),
      windows: [{ label: "7d", window_minutes: 10080, used_percent: 6, resets_at: iso(5 * 24 * H) }],
    };
    const html = renderToStaticMarkup(<UsageBars accounts={[codex]} now={NOW} />);
    expect(html).toContain("Codex Prolite");
    expect(html.match(/role="progressbar"/g)).toHaveLength(1);
    expect(html.match(/data-usage-window="7d"/g)).toHaveLength(1);
    expect(html).not.toContain('data-usage-window="5h"');
    expect(html).toContain("剩 94%");
    expect(html).toContain("5 天后重置");
  });
  it("renders both plan and per-model windows for mixed accounts, and visually distinguishes same-length model windows", () => {
    const mixed = account("m", 42, 51, { name: "claude-seat" });
    mixed.windows.push({ label: "7d", window_minutes: 10080, used_percent: 100, resets_at: iso(2 * 24 * H), model: "Fable" });
    const mixedHtml = renderToStaticMarkup(<UsageBars accounts={[mixed]} now={NOW} />);
    expect(mixedHtml.match(/role="progressbar"/g)).toHaveLength(3);
    expect(mixedHtml).toContain("5h");
    expect(mixedHtml).toContain("7d · Fable");
    expect(mixedHtml).toContain("剩 58%");
    expect(mixedHtml).toContain("剩 49%");
    expect(mixedHtml).toContain("剩 0%");
    expect(mixedHtml).toContain('data-usage-model="Fable"');

    const modelOnly: UsageAccount = {
      id: "models-only",
      provider: "claude",
      name: "model-seat",
      sampled_at: iso(-12_000),
      windows: [
        { label: "7d", window_minutes: 10080, used_percent: 85, resets_at: iso(24 * H), model: "Beta" },
        { label: "7d", window_minutes: 10080, used_percent: 25, resets_at: iso(48 * H), model: "Alpha" },
      ],
    };
    const modelHtml = renderToStaticMarkup(<UsageBars accounts={[modelOnly]} now={NOW} />);
    expect(modelHtml.match(/role="progressbar"/g)).toHaveLength(2);
    expect(modelHtml).toContain("7d · Alpha");
    expect(modelHtml).toContain("7d · Beta");
    expect(modelHtml.indexOf("7d · Alpha")).toBeLessThan(modelHtml.indexOf("7d · Beta"));
    expect(modelHtml).toContain("剩 75%");
    expect(modelHtml).toContain("剩 15%");
    expect(modelHtml).toMatch(/bg-green[^>]*style="width:75%/);
    expect(modelHtml).toMatch(/bg-red[^>]*style="width:15%/);
  });
  it("shows pay-as-you-go balance accounts (DeepSeek) without faking percentages and satisfies provider check", () => {
    const ds: UsageAccount = {
      id: "claude-ds",
      provider: "claude",
      name: "DeepSeek",
      plan: "按量余额",
      sampled_at: iso(-12_000),
      windows: [],
      balance: { available: true, currency: "CNY", total: "66.37", granted: "0.00", topped_up: "66.37" },
      local: true,
      machines: ["HK22PR246R"],
    };
    const strip = renderToStaticMarkup(<UsageBars accounts={[account("a", 83, 83, { name: "AGY Pro", provider: "agy" }), ds]} now={NOW} />);
    expect(strip).toContain("AGY Pro");
    expect(strip).toContain("剩 17%");
    expect(strip).toContain("DeepSeek");
    expect(strip).toContain("剩余 ¥66.37");
    expect(strip.match(/role="progressbar"/g)).toHaveLength(2);
    const pop = renderToStaticMarkup(<UsagePopover accounts={[ds]} now={NOW} />);
    expect(pop).toContain("按量余额");
    expect(pop).toContain("剩余 ¥66.37");
    expect(pop).toContain("按量计费 · 无周期上限");
    expect(pop).toContain("充值 ¥66.37 · 赠金 ¥0.00");
    expect(unconnectedUsageProviders([{ name: "claude" }], [ds])).toEqual([]);
  });
  it("stays a static card without an expandable popover", () => {
    const html = renderToStaticMarkup(<UsageBars accounts={[account("a", 10, 20, { problem: "unreachable" })]} now={NOW} />);
    expect(html).not.toContain('role="dialog"');
    expect(html).not.toContain("aria-haspopup");
    expect(renderToStaticMarkup(<UsagePopover accounts={[account("a", 10, 20, { problem: "unreachable" })]} now={NOW} />)).toContain("网关暂时读不到，显示的是上次的数字");
  });
  it("marks a stale account", () => {
    expect(renderToStaticMarkup(<UsageBars accounts={[account("a", 10, 20, { stale: true })]} now={NOW} />)).toContain("数据已过期");
  });
  it("marks a kept account stale once its stale_at has passed, though the hub said it was fresh (#1905)", () => {
    const kept = account("a", 10, 20, { stale_at: iso(-60_000) });
    expect(renderToStaticMarkup(<UsageBars accounts={[kept]} now={NOW} />)).toContain("数据已过期");
    expect(renderToStaticMarkup(<UsageBars accounts={[{ ...kept, stale_at: iso(60_000) }]} now={NOW} />)).not.toContain("数据已过期");
  });
  it("renders muted sample status, account dividers, and company-funded rows in the sidebar strip", () => {
    const a = account("a", 10, 20, { probe: { at: iso(-60_000), refresh_seconds: 1800 } });
    const html = renderToStaticMarkup(
      <UsageBars
        accounts={[a]}
        company={[{ id: "corp-codex", note: "TeamPlan", badge: "公司付费" }]}
        now={NOW}
      />,
    );
    expect(html).toMatch(/<small[^>]*text-ink-3[^>]*>上次采样/);
    expect(html).toContain('data-usage-company="corp-codex"');
    expect(html).toContain("公司付费");
  });
});

describe("the popover", () => {
  it("lists every window with percent, countdown, sample age and the pace", () => {
    // 5h window, 2h elapsed = 40% expected: 70% is over; 7d window, 5 days elapsed (~71%): 10% is under
    const html = renderToStaticMarkup(<UsagePopover accounts={[account("a", 70, 10)]} now={NOW} />);
    expect(html).toContain("12秒钟前");
    expect(html).toContain("5h");
    expect(html).toContain("7d");
    expect(html).toContain("剩余 30%");
    expect(html).toContain("剩余 90%");
    expect(html).toContain("13:00 重置");
    expect(html).toContain("2 天 3 小时后重置");
    expect(html).toContain("用得偏快");
    expect(html).toContain("用得偏慢");
    expect(html.match(/data-pace-tick/g)).toHaveLength(2);
  });
  it("draws no pace hint in the first 5% of a window, nor a tick", () => {
    const a = account("a", 90, 90);
    a.windows[0].resets_at = iso(4.9 * H + 0.05 * H); // 5h window just started
    const html = renderToStaticMarkup(<UsagePopover accounts={[a]} now={NOW} />);
    expect(html.match(/data-pace-tick/g)).toHaveLength(1);
    expect(html.match(/用得偏快/g)).toHaveLength(1);
  });
  it("is a labelled dialog", () => {
    expect(renderToStaticMarkup(<UsagePopover accounts={[account("a", 1, 1)]} now={NOW} />)).toContain('role="dialog" aria-label="订阅额度"');
  });
  it("hoists a shared host to the header, renders company-funded entries, and styles sample status muted", () => {
    const html = renderToStaticMarkup(
      <UsagePopover
        accounts={[
          account("u", 0, 3, { name: "AGY Ultra", provider: "agy", machines: ["WORKSTATION"], probe: { at: iso(-60_000), schedule_seconds: 1800 } }),
          account("p", 0, 0, { name: "AGY Pro", provider: "agy", machines: ["WORKSTATION"], probe: { at: iso(-60_000), schedule_seconds: 1800 } }),
        ]}
        companyLaunchers={[{ id: "codex-company", note: "TeamPlan · 不限个人额度" }]}
        now={NOW}
      />,
    );
    expect(html).toContain('data-usage-shared-host="true"');
    expect(html.match(/WORKSTATION/g)).toHaveLength(1);
    expect(html).toContain('data-usage-company="codex-company"');
    expect(html).toContain("公司");
    expect(html).toContain("TeamPlan · 不限个人额度");
    expect(html).toMatch(/<small[^>]*text-ink-3/);
  });
});

describe("where the numbers came from (#2595)", () => {
  const mixed = (): UsageAccount[] => [
    account("a", 20, 30, { name: "work-claude", plan: "Max", local: true, machines: ["MacBook"], sources: ["Relay"] }),
    account("b", 5, 10, { name: "team-seat", plan: "Plus", sources: ["Relay", "Team pool"] }),
    account("c", 40, 50, { name: "Codex Pro", plan: "pro", local: true }),
    account("d", 1, 2, { name: "team-seat-3", sources: ["Relay"], stale: true, problem: "unreachable" }),
  ];
  it("names the sources of each account in the popover, the computers first", () => {
    const html = renderToStaticMarkup(<UsagePopover accounts={mixed()} now={NOW} />);
    expect(html).toContain("MacBook · Relay");
    expect(html).toContain(">电脑<"); // an account an older hub only marks local
    expect(html).toContain("Relay · Team pool");
    expect(html.match(/data-usage-source/g)).toHaveLength(4); // every account has a source line (the plan or the sources)
  });
  it("writes the plan beside the name unless the name already says it", () => {
    const html = renderToStaticMarkup(<UsagePopover accounts={mixed()} now={NOW} />);
    expect(html).toContain(">Max<");
    expect(html).toContain(">Plus<");
    expect(html).not.toContain(">pro<"); // "Codex Pro" says it already
  });
  it("says when the gateway could not be read and these are its last numbers", () => {
    const html = renderToStaticMarkup(<UsagePopover accounts={mixed()} now={NOW} />);
    expect(html).toContain("网关暂时读不到，显示的是上次的数字");
    expect(html.match(/网关暂时读不到/g)).toHaveLength(1);
  });
  it("says why a gateway's numbers are old: a refused key is not a network problem (#1902)", () => {
    const one = (problem: string) => renderToStaticMarkup(<UsagePopover accounts={[account("r", 1, 2, { name: "seat", sources: ["Relay"], stale: true, problem })]} now={NOW} />);
    expect(one("rejected")).toContain("网关不认这把 Key，请到管理界面 → 用量来源更新");
    expect(one("rejected")).not.toContain("网关暂时读不到");
    expect(one("failed")).toContain("读网关出错，显示的是上次的数字");
    expect(one("error")).toContain("网关读这个账号失败");
    expect(one("something-newer")).not.toContain("text-orange"); // a reason this build doesn't know: no words, still faded
    expect(one("something-newer")).toContain("opacity-70");
  });
  it("labels a per-model window by its model, and keeps it apart from the plan's own", () => {
    const a = account("m", 10, 20, { name: "claude-seat", sources: ["Relay"] });
    a.windows.push({ label: "7d", window_minutes: 10080, used_percent: 100, resets_at: iso(2 * 24 * H + 3 * H), model: "Fable" });
    const html = renderToStaticMarkup(<UsagePopover accounts={[a]} now={NOW} />);
    expect(html).toContain("data-usage-model");
    expect(html).toContain(">Fable<");
    expect(html).toContain("claude-seat 7d（Fable）：剩余 0%（已用 100%）");
    expect(html.match(/role="progressbar"/g)).toHaveLength(3);
  });
  it("puts the sources in the tooltip of a sidebar bar", () => {
    const html = renderToStaticMarkup(<UsageBars accounts={mixed().slice(0, 1)} now={NOW} />);
    expect(html).toContain("来源：MacBook · Relay");
  });
  it("lists active providers without usage data and hands setup off to the assistant on click", () => {
    const live = [account("c", 40, 75, { provider: "codex", name: "Codex Pro", local: true })];
    const unconnected = unconnectedUsageProviders(
      [
        { name: "claude" },
        { name: "codex", agent: "codex" },
        { name: "agy", agent: "agy" },
      ],
      live,
    );
    expect(unconnected).toEqual([
      { id: "claude", title: "Claude Code", agent: "claude" },
      { id: "agy", title: "Antigravity", agent: "agy" },
    ]);

    const strip = renderToStaticMarkup(<UsageBars accounts={live} unconnected={unconnected} now={NOW} />);
    expect(strip).toContain("Codex Pro");
    expect(strip).toContain("Claude Code");
    expect(strip).toContain("Antigravity");
    expect(strip).toContain("未接入");

    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    const events: DraftEvent[] = [];
    const off = onDraftEvent("persona-new", (e) => events.push(e));
    let closed = false;
    try {
      act(() => root.render(<UsagePopover accounts={live} unconnected={unconnected} now={NOW} onClose={() => { closed = true; }} />));
      expect(host.textContent).toContain("让助手接入");
      act(() => host.querySelector<HTMLButtonElement>("[data-usage-connect=claude]")!.click());
      expect(closed).toBe(true);
      expect(events).toHaveLength(1);
      expect(events[0]).toMatchObject({ type: "replace" });
      expect((events[0] as { text: string }).text).toContain("Claude Code");
    } finally {
      off();
      act(() => root.unmount());
      host.remove();
    }
  });
});

describe("reporter probe outcomes", () => {
  it.each([
    ["", "等待下一轮采样"],
    ["request_timeout", "请求超时"],
    ["unknown_stage", "旧记录未区分取钥和请求阶段"],
    ["key_unavailable", "取钥失败"],
    ["dns", "DNS 解析失败"],
    ["failed", "探测出错"],
    ["timeout", "超时"],
    ["invalid_grant", "认证失效（invalid_grant）"],
    ["network", "网络错误"],
    ["rate_limit", "限流（429）"],
    ["not_logged_in", "未登录"],
    ["waiting_pro_quota", "等待 Pro 额度样本"],
    ["companion_quota_failed", "伴随进程采样失败"],
    ["token_expired", "登录令牌已过期"],
    ["unverified", "待核实凭据"],
  ])("shows the attempt time and result in both views (%s)", (reason, label) => {
    const a = account("agy", 15, 25, {
      sampled_at: iso(-H),
      stale: true,
      probe: { at: iso(-60_000), refresh_seconds: 300, reason },
    });
    for (const View of [UsageBars, UsagePopover]) {
      const html = renderToStaticMarkup(<View accounts={[a]} now={NOW} />);
      if (reason) expect(html).toContain("09:59 本次探测失败");
      expect(html).toContain("上次采样 09:00");
      expect(html).toContain(label);
      expect(html).toContain("已过期");
    }
  });
  it("keeps a failed first attempt visible without inventing a sample, a balance, or a green dot", () => {
    const a = account("ds", 0, 0, { windows: [], sampled_at: "0001-01-01T00:00:00Z", probe: { at: iso(0), reason: "network", refresh_seconds: 300 } });
    for (const View of [UsageBars, UsagePopover]) {
      const html = renderToStaticMarkup(<View accounts={[a]} now={NOW} />);
      expect(html).toContain("网络错误");
      expect(html).not.toContain("progressbar");
      expect(html).not.toContain("0001");
      expect(html).not.toContain("bg-green");
      expect(html).toContain("bg-red");
    }
  });
  it("renders a neutral dot instead of green when empty windows are waiting or unverified", () => {
    for (const reason of ["waiting_pro_quota", "unverified", "agy_profile_protected"]) {
      const a = account("pro", 0, 0, {
        windows: [],
        sampled_at: "0001-01-01T00:00:00Z",
        probe: { at: iso(0), reason, refresh_seconds: 900 },
      });
      for (const View of [UsageBars, UsagePopover]) {
        const html = renderToStaticMarkup(<View accounts={[a]} now={NOW} />);
        expect(html).not.toContain("bg-green");
        expect(html).toContain("bg-ink-3");
      }
    }
  });
});

it("labels only the expired window when a partial check refreshes the account", () => {
  const a = account("agy", 12, 20, {probe:{at:iso(0),refresh_seconds:300}});
  a.windows[0].stale_at = iso(-1);
  a.windows[1].stale_at = iso(300_000);
  for (const View of [UsageBars, UsagePopover]) {
    const html = renderToStaticMarkup(<View accounts={[a]} now={NOW}/>);
    expect(html.match(/已过期/g)).toHaveLength(1);
    expect(html.indexOf("已过期")).toBeLessThan(html.lastIndexOf("7d"));
  }
});

it("renders a legacy balance without claiming a successful or year-one sample", () => {
  const a = account("legacy", 0, 0, {sampled_at:"0001-01-01T00:00:00Z",windows:[],
    balance:{available:true,total:"18",currency:"CNY"},probe:{refresh_seconds:300}});
  for (const View of [UsageBars, UsagePopover]) {
    const html = renderToStaticMarkup(<View accounts={[a]} now={NOW}/>);
    expect(html).toContain("无探测或采样时间记录");
    expect(html).not.toContain("成功");
    expect(html).not.toContain("年前");
  }
});

it("keeps the 13:09 exhausted weekly sample fresh through the next round and its grace period", () => {
  const start = new Date(2026, 10, 29, 13, 9).getTime();
  const stamp = (m: number) => new Date(start + m*60_000).toISOString();
  for (const legacy of [true, false]) {
    const a = account("Codex", 0, 100, {
      sampled_at: stamp(0), probe: {at: stamp(0), refresh_seconds: 300, schedule_seconds: legacy ? undefined : 1800},
      stale_at: stamp(legacy ? 5 : 35), stale: legacy,
      windows: [{ label: "7d", window_minutes: 10080, used_percent: 100, sampled_at: stamp(0), stale_at: stamp(legacy ? 5 : 35) }],
    });
    for (const View of [UsageBars, UsagePopover]) {
      for (const minutes of [29, 30, 35, 36]) {
        const html = renderToStaticMarkup(<View accounts={[a]} now={start + minutes*60_000} />);
        expect(html).toContain(`上次采样 13:09（${minutes} 分钟前）`);
        expect(html).toContain("0%");
        expect(html.includes("已过期")).toBe(minutes > 35);
        expect(html.includes("等待下一轮")).toBe(minutes > 35);
      }
      a.probe!.missed_sleep_at = stamp(29);
      const html = renderToStaticMarkup(<View accounts={[a]} now={start + 36*60_000} />);
      expect(html).toContain("13:38 机器睡眠中，错过该轮采样");
      expect(html).not.toContain("探测失败");
      a.probe!.reason = "timeout"; // Old failure is not the outcome of the missed round.
      expect(renderToStaticMarkup(<View accounts={[a]} now={start + 36*60_000} />)).not.toContain("本次探测失败");
      delete a.probe!.reason;
      delete a.probe!.missed_sleep_at;
    }
  }
});

it("shows the original 7d clock after a partial 5h refresh and decodes legacy DeepSeek failures", () => {
  const a = account("Codex", 10, 100, {sampled_at: iso(-60_000), probe:{at:iso(-60_000),refresh_seconds:300}});
  a.windows[0].sampled_at = a.sampled_at;
  a.windows[1].sampled_at = iso(-29 * 60_000);
  const ds = account("legacy", 0, 0, {name:"DeepSeek · 该档案采样失败 · 13:09 · timeout",
    windows:[], sampled_at:"0001-01-01T00:00:00Z", probe:{at:iso(-60_000),reason:"timeout",refresh_seconds:300}});
  for (const View of [UsageBars, UsagePopover]) {
    const html = renderToStaticMarkup(<View accounts={[a, ds]} now={NOW} />);
    expect(html).toContain("上次采样 09:59（1 分钟前）");
    expect(html).toContain("上次采样 09:31（29 分钟前）");
    expect(html).toContain("旧记录未区分取钥和请求阶段");
    expect(html).not.toMatch(/timeout|超时|已过期/);
  }
});

it("hides an older missed-sleep notice once a newer sample succeeds, while keeping it for unsampled cards", () => {
  const sampledOld = new Date(2026, 11, 10, 10, 24).toISOString();
  const missedAt = new Date(2026, 11, 10, 10, 54).toISOString();
  const sampledNew = new Date(2026, 11, 10, 11, 8).toISOString();
  const now = new Date(2026, 11, 10, 11, 8, 6).getTime();

  const refreshed = account("Codex Prolite", 0, 77, {
    sampled_at: sampledNew,
    probe: { at: sampledNew, refresh_seconds: 300, missed_sleep_at: missedAt },
    windows: [{ label: "7d", window_minutes: 10080, used_percent: 77, sampled_at: sampledNew }],
  });
  const exact = account("DeepSeek", 0, 0, {
    sampled_at: missedAt,
    windows: [],
    balance: { available: true, total: "59.05", currency: "CNY" },
    probe: { at: missedAt, refresh_seconds: 1800, missed_sleep_at: missedAt },
  });
  const stillOld = account("AGY Pro", 0, 0, {
    sampled_at: sampledOld,
    stale: true,
    probe: { at: sampledOld, refresh_seconds: 900, missed_sleep_at: missedAt },
    windows: [{ label: "5h", window_minutes: 300, used_percent: 0, sampled_at: sampledOld }],
  });

  for (const View of [UsageBars, UsagePopover]) {
    const refreshedHtml = renderToStaticMarkup(<View accounts={[refreshed, exact]} now={now} />);
    expect(refreshedHtml).toContain("上次采样 11:08");
    expect(refreshedHtml).toContain("上次采样 10:54");
    expect(refreshedHtml).not.toContain("机器睡眠中");

    const oldHtml = renderToStaticMarkup(<View accounts={[stillOld]} now={now} />);
    expect(oldHtml).toContain("上次采样 10:24");
    expect(oldHtml).toContain("10:54 机器睡眠中，错过该轮采样");
  }
});
