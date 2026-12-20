// Probe and missed-sleep diagnostics for the classic sidebar quota card; loaded lazily only when an account carries
// probe metadata so the 22 probe i18n strings stay outside the first-screen early catalog budget.
import { formatDate, t as tr } from "../i18n";
import { isHistoricalCodexReading, sampleAge, type UsageAccount, type UsageWindow } from "../lib/usage-windows";

const protectionReasons: Record<string, string> = {
  agy_profile_protected: "usage.probe_protected",
  agy_profile_awaiting_confirmation: "usage.probe_awaiting",
  agy_protection_config_invalid: "usage.probe_invalid_policy",
};

const probeReasons: Readonly<Record<string, string>> = {
  invalid_grant: "usage.probe_invalid_grant",
  rejected: "usage.probe_rejected",
  network: "usage.probe_network",
  rate_limit: "usage.probe_rate_limit",
  timeout: "usage.probe_timeout",
  request_timeout: "usage.probe_request_timeout",
  unknown_stage: "usage.probe_unknown_stage",
  key_unavailable: "usage.probe_key",
  dns: "usage.probe_dns",
  not_logged_in: "usage.probe_not_logged_in",
  waiting_pro_quota: "usage.probe_waiting_pro_quota",
  companion_quota_failed: "usage.probe_companion_quota_failed",
  token_expired: "usage.probe_token_expired",
  unverified: "usage.probe_unverified",
};

/** Probe and missed-sleep diagnostic line; missed-sleep notice clears automatically once a newer sample arrives. */
export function probeText(a: UsageAccount, now: number, sample = a.sampled_at, stale = a.stale): string {
  const p = a.probe;
  if (!p) {
    if (isHistoricalCodexReading(a)) return tr("usage.codex_local_reading");
    if (a.notice?.trim()) return a.notice.trim();
    if (a.headline?.trim() && a.windows.length === 0) return a.headline.trim();
    return stale || a.problem ? tr("usage.stale_title") : "";
  }
  if (p.reason && protectionReasons[p.reason]) return tr(protectionReasons[p.reason]);
  const sampled = Date.parse(sample);
  const clock = (at: string) => formatDate(at, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  const parts: string[] = [];
  if (sampled > 0) {
    const minutes = Math.floor((now - sampled) / 60_000);
    const age = minutes >= 1 && minutes < 60 ? tr("usage.probe_minutes_ago", { minutes }) : sampleAge(sample, now);
    parts.push(tr("usage.probe_sample", { time: clock(sample), age }));
  }
  if (stale && sampled > 0) parts.push(tr("usage.probe_expired"));
  const missed = Date.parse(p.missed_sleep_at ?? "");
  const activeMissed = missed > 0 && !(sampled > 0 && sampled >= missed) ? missed : NaN;
  const attempt = Date.parse(p.at ?? "");
  const failed = Boolean(p.reason) && !(attempt < sampled) && !(activeMissed > (attempt || 0));
  if (failed) {
    if (p.at) parts.push(tr("usage.probe_failure", { time: clock(p.at) }));
    parts.push(tr(probeReasons[p.reason!] ?? "usage.probe_error"));
  }
  if (stale && !failed && !(activeMissed > sampled)) parts.push(tr("usage.probe_waiting"));
  if (activeMissed > 0) parts.push(tr("usage.probe_sleep", { time: clock(p.missed_sleep_at!) }));
  return parts.join(" · ") || tr("usage.probe_unknown");
}

export function windowProbeText(a: UsageAccount, w: UsageWindow, now: number): string {
  const stale = Boolean(w.stale_at) && now > Date.parse(w.stale_at!);
  if (w.sampled_at && Date.parse(w.sampled_at) !== Date.parse(a.sampled_at)) {
    return probeText(a, now, w.sampled_at, stale);
  }
  return stale && !a.stale ? probeText(a, now, w.sampled_at, true) : "";
}
