// Inline conclusion extraction for pending-review cards: reuses existing Todo, Supervision, BriefResult, FeedItem,
// and BriefRow fields to render 1-3 lines (summary, evidence, caveats) plus clickable PR/report/conversation links.
import { t } from "../i18n";
import { parseAPIError } from "./api-errors";
import { resultOf } from "./brief";
import { field, receiptState, type BriefRow, type FeedItem } from "./feed";
import { plainMarkdown } from "./plain-markdown";
import { autoReviewLine, checkCount, checklist, isSupervisionText, latestReview } from "./supervision";
import { heldDelivery, type Todo } from "./todos";

export interface ReviewConclusionLine {
  kind: "summary" | "evidence" | "caveat";
  text: string;
}

export interface ReviewConclusionLink {
  kind: "pr" | "report" | "conversation";
  label: string;
  url?: string;
  title?: string;
  conversation?: { kind: "agent"; mid: string; sid: string } | { kind: "origin"; sid: string; manager?: string };
}

export interface ReviewConclusion {
  lines: ReviewConclusionLine[];
  previewLines: ReviewConclusionLine[];
  collapsible: boolean;
  oneLine?: string;
  empty: boolean;
  verdictCarriesConclusion: boolean;
  links: ReviewConclusionLink[];
}

export interface ReviewConclusionInput {
  todo?: Todo;
  row?: Pick<BriefRow, "verdict" | "detail" | "link" | "outcome" | "recommend">;
  feed?: readonly FeedItem[];
}

const MAX_LINES = 3;
const MAX_UNITS = 140; // ~70 CJK / ~140 ASCII chars (fits <= 3 lines in a narrow tray card)
const MAX_LINKS = 4;

// Matches server-generated status headers across zh-Hans, en, ja (server/internal/i18n/locales/*/assistant-reports.json).
const VERDICT_PREFIX_RE = /^(?:[✅⛔🤔📌🏁]\s*)?(?:做[完不]了|要你拍板|需要你决定|Done|Cannot be done|Needs your decision|完了|できません|あなたの判断が必要です)\s*[：:]\s*/iu; // i18n-ignore: matches server-localized verdict prefixes
const BOILERPLATE_ONLY_RE = /^(?:[✅⛔🤔📌🏁]\s*)?(?:(?:做|这一轮做|已)?完[了成]?|验收通过|(?:已验收|督办已核对证据)(?:[，,]\s*标为已验证)?|已部署(?:[，,]\s*按下面验收)?|达到了派活时要的结果|done|turn finished|accepted|deployed(?:,\s*check it below)?|(?:checked|the supervisor checked the evidence):\s*marked verified|met what it was for|(?:このターン)?完了|承認済み|デプロイ済み(?:[。.]\s*下の手順で確認してください)?|(?:確認済み：|監督役が証拠を確認し、)\s*検証済みにしました|求めていた結果に届きました)[。.!！\s]*$/iu; // i18n-ignore: matches server-localized boilerplate status lines

const MD_LINK_RE = /\[([^\]\n]{1,80})\]\((https?:\/\/[^\s)<>]+)\)/g;
const RAW_URL_RE = /https?:\/\/[^\s<>()[\]"'，。；、）]+/g; // i18n-ignore: stops before CJK punctuation
const PR_RE = /\/(?:pull|pulls|merge_requests)\/(\d+)(?:\/|$)/i;
const MR_RE = /\/merge_requests\/(\d+)(?:\/|$)/i;
const REPORT_RE = /(?:report|docs?|wiki|feishu|larkoffice|notion|artifact|summary|\.(?:md|html?|pdf)\b)/i;

const str = (v: unknown) => (typeof v === "string" ? v.trim() : "");
const norm = (s: string) => s.toLowerCase().replace(/\s+/g, " ").trim();
const isFinal = (v: string | undefined) => v === "accepted" || v === "cancelled";
const isReportEnd = (k: string | undefined) => k === "done" || k === "blocked";
const cw = (c: string) => (c.charCodeAt(0) > 0x2e7f ? 2 : 1);
const tsOf = (iso: string | undefined) => (iso ? Date.parse(iso) || 0 : 0);
const afterFloor = (iso: string | undefined, floor: number) => !floor || tsOf(iso) >= floor;

export function stripVerdictPrefix(text: string | undefined): string {
  const s = str(text);
  return s ? s.replace(VERDICT_PREFIX_RE, "").trim() : "";
}

export function isBoilerplateConclusion(text: string | undefined): boolean {
  const s = str(text);
  if (!s || BOILERPLATE_ONLY_RE.test(s)) return true;
  const inner = stripVerdictPrefix(s);
  return !inner || BOILERPLATE_ONLY_RE.test(inner);
}

function usableText(raw: string | undefined): string | undefined {
  const s = str(raw);
  return !s || isSupervisionText(s) || isBoilerplateConclusion(s) || parseAPIError(s) ? undefined : s;
}

function parseHttpUrl(raw: string | undefined): URL | null {
  const cleaned = str(raw).replace(/[.,;:!?。，；：！？）)]+$/u, ""); // i18n-ignore: strips trailing punctuation from URLs
  if (!cleaned) return null;
  try {
    const u = new URL(cleaned);
    return u.protocol === "http:" || u.protocol === "https:" ? u : null;
  } catch {
    return null;
  }
}

function prLabel(u: URL): string | null {
  const mr = MR_RE.exec(u.pathname)?.[1];
  if (mr) return t("todos.stage_mr_n", { n: mr });
  const pr = PR_RE.exec(u.pathname)?.[1];
  return pr ? t("todos.stage_pr_n", { n: pr }) : null;
}

function cleanInline(text: string): string {
  return plainMarkdown(text.replace(RAW_URL_RE, (u) => {
    const p = parseHttpUrl(u);
    return p ? (prLabel(p) ?? "") : u;
  })).replace(/\s+/g, " ").trim();
}

function splitCleanLines(raw: string | undefined): string[] {
  const out: string[] = [];
  for (const part of str(raw).split(/\r?\n/)) {
    const c = cleanInline(part);
    if (c && !isBoilerplateConclusion(c) && !isSupervisionText(c) && !parseAPIError(c) && !out.includes(c)) out.push(c);
  }
  return out;
}

function unitsOf(text: string): number {
  let n = 0;
  for (const c of text) n += cw(c);
  return n;
}

function clipUnits(text: string, max: number): { text: string; truncated: boolean } {
  if (unitsOf(text) <= max) return { text, truncated: false };
  const lim = Math.max(4, max - 2);
  let out = "", used = 0;
  for (const c of text) {
    const w = cw(c);
    if (used + w > lim) break;
    out += c;
    used += w;
  }
  return { text: `${out.trimEnd()}…`, truncated: true };
}

function buildPreview(lines: ReviewConclusionLine[]): { previewLines: ReviewConclusionLine[]; collapsible: boolean } {
  if (!lines.length) return { previewLines: [], collapsible: false };
  const omitted = lines.length > MAX_LINES;
  const firstCav = lines.findIndex((l) => l.kind === "caveat");
  const chosen = !omitted ? lines : firstCav >= MAX_LINES ? [lines[0], lines[1], lines[firstCav]] : lines.slice(0, MAX_LINES);

  const actual = chosen.map((l) => unitsOf(l.text));
  const caps = chosen.length === 1 ? [MAX_UNITS] : chosen.length === 2 ? [84, 56] : [50, 44, 46];
  const budgets = actual.map((u, i) => Math.min(u, caps[i]));
  let slack = MAX_UNITS - budgets.reduce((a, b) => a + b, 0);
  const order = chosen.map((_, i) => i).sort((a, b) => (chosen[a].kind === "caveat" ? 0 : 1) - (chosen[b].kind === "caveat" ? 0 : 1) || a - b);
  for (const i of order) {
    if (slack <= 0) break;
    const give = Math.min(Math.max(0, actual[i] - budgets[i]), slack);
    budgets[i] += give;
    slack -= give;
  }

  let truncated = omitted;
  const previewLines = chosen.map((line, i) => {
    const c = clipUnits(line.text, budgets[i]);
    if (c.truncated) truncated = true;
    return { kind: line.kind, text: c.text };
  });
  return { previewLines, collapsible: truncated };
}

function pickConversation(todo: Todo | undefined): ReviewConclusionLink | undefined {
  if (!todo) return undefined;
  const valid = (Array.isArray(todo.agents) ? todo.agents : []).filter((a) => a && typeof a.machine_id === "string" && a.machine_id && typeof a.session_id === "string" && a.session_id);
  const active = valid.filter((a) => !a.released_at);
  const chosen = active.find((a) => !a.start_error) ?? active[0] ?? valid.at(-1);
  if (chosen) return { kind: "conversation", label: t("assistant-brief.link_conversation"), title: chosen.title || todo.title, conversation: { kind: "agent", mid: chosen.machine_id, sid: chosen.session_id } };
  const origin = str(todo.origin);
  return origin ? { kind: "conversation", label: t("assistant-brief.link_conversation"), title: todo.title, conversation: { kind: "origin", sid: origin, manager: todo.manager } } : undefined;
}

export function extractReviewConclusion(input: ReviewConclusionInput): ReviewConclusion {
  const { todo, row, feed } = input;
  const sup = todo?.supervision;
  const review = latestReview(sup);
  const reopenedMs = tsOf(todo?.reopened_at ?? undefined);
  const allItems = Array.isArray(feed) && todo?.id ? feed.filter((it) => it && it.ref === todo.id) : [];

  // Current round lower bound: reopen timestamp OR latest non-final review (rework/parked/needs_user), so an
  // earlier rejected round's receipts/reports cannot resurrect when rework leaves reopened_at unset.
  let roundFloorMs = reopenedMs;
  for (const r of sup?.reviews ?? []) {
    if (!isFinal(r.verdict)) roundFloorMs = Math.max(roundFloorMs, tsOf(r.at));
  }
  for (const it of allItems) {
    if (it.kind === "review" && !isFinal(field(it, "verdict"))) roundFloorMs = Math.max(roundFloorMs, tsOf(it.at));
  }

  // Positive final-state allowlist: only finalized supervision states (or unsupervised todos) may read review notes.
  const supFinal = !sup || isFinal(sup.state);
  const finalReview = supFinal && review && isFinal(review.verdict) && afterFloor(review.at, roundFloorMs) ? review : undefined;
  const finalProgress = sup?.progress && isReportEnd(sup.progress.kind) && afterFloor(sup.progress.at, roundFloorMs) ? sup.progress : undefined;

  // Take the latest feed item per kind first, then validate its state/kind (never skip a latest interrupted/question/non-final event).
  const roundItems = allItems.filter((it) => afterFloor(it.at, roundFloorMs));
  const rawReceipt = roundItems.filter((it) => it.kind === "receipt").at(-1);
  const latestReceipt = rawReceipt && receiptState(rawReceipt) === "done" ? rawReceipt : undefined;
  const rawReview = roundItems.filter((it) => it.kind === "review").at(-1);
  const latestReviewFeed = supFinal && rawReview && isFinal(field(rawReview, "verdict")) ? rawReview : undefined;
  const rawReport = roundItems.filter((it) => it.kind === "report").at(-1);
  const latestReportFeed = rawReport && isReportEnd(field(rawReport, "kind")) ? rawReport : undefined;

  // 1. Collect clickable links (PRs, reports/evidence URLs, conversation).
  const externalLinks: ReviewConclusionLink[] = [];
  const seenUrls = new Set<string>();
  const addUrl = (raw: string | undefined, hint?: string, forcePr = false) => {
    const u = parseHttpUrl(raw);
    if (!u) return;
    const url = u.toString();
    if (seenUrls.has(url) || externalLinks.length >= MAX_LINKS) return;
    seenUrls.add(url);
    const pr = prLabel(u);
    if (forcePr || pr) {
      externalLinks.push({ kind: "pr", label: pr ?? t("todos.stage_pr"), url, title: url });
      return;
    }
    const h = str(hint);
    const label = h && !/^https?:\/\//i.test(h) && h.length <= 24 ? h : REPORT_RE.test(u.hostname + u.pathname) ? t("assistant-brief.link_report") : (u.hostname || t("assistant-brief.link_reference"));
    externalLinks.push({ kind: "report", label, url, title: url });
  };
  const scanUrls = (text: string | undefined) => {
    const s = str(text);
    if (!s) return;
    for (const m of s.matchAll(MD_LINK_RE)) addUrl(m[2], m[1]);
    for (const m of s.matchAll(RAW_URL_RE)) addUrl(m[0]);
  };

  if (todo?.pr_url) addUrl(todo.pr_url, undefined, true);
  for (const pr of todo?.other_prs ?? []) if (pr?.url) addUrl(pr.url, undefined, true);
  if (latestReceipt) addUrl(field(latestReceipt, "pr"), undefined, true);
  if (row?.link) addUrl(row.link);
  for (const txt of [finalReview?.note, finalReview?.reason, finalProgress?.detail, finalProgress?.text, row?.detail]) scanUrls(txt);

  // Filter stale pre-reopen criteria & brief results when reopened_at is set.
  const checks = checklist(sup).filter((c) => !reopenedMs || !c.at || tsOf(c.at) >= reopenedMs);
  const rawBriefRes = resultOf(todo);
  const briefRes = rawBriefRes && (!reopenedMs || !rawBriefRes.at || tsOf(rawBriefRes.at) >= reopenedMs) ? rawBriefRes : undefined;
  for (const c of checks) scanUrls(c.evidence);
  for (const c of briefRes?.criteria ?? []) scanUrls(c.evidence);

  const conv = pickConversation(todo);
  const links: ReviewConclusionLink[] = [...externalLinks, ...(conv ? [conv] : [])];

  // 2. Primary conclusion summary lines.
  const checkReason = todo?.check?.verdict === "done" && afterFloor(todo.check.at, roundFloorMs) ? todo.check.reason : undefined;
  const doneReason = todo?.done_at && afterFloor(todo.done_at, roundFloorMs) ? todo.done_reason : undefined;
  const candidates = [
    usableText(finalReview?.note),
    row?.outcome !== "decide" ? usableText(finalReview?.reason) : undefined,
    usableText(finalProgress?.detail),
    usableText(finalProgress?.text),
    usableText(finalProgress?.line),
    latestReviewFeed ? usableText(field(latestReviewFeed, "note")) : undefined,
    latestReceipt ? usableText(field(latestReceipt, "summary")) : undefined,
    latestReportFeed ? usableText(field(latestReportFeed, "text")) : undefined,
    usableText(row?.detail),
    usableText(doneReason),
    usableText(checkReason),
  ];

  const verdictText = str(row?.verdict);
  const verdictCarriesConclusion = Boolean(verdictText) && !isSupervisionText(verdictText) && !isBoilerplateConclusion(verdictText);
  const verdictNorm = norm(stripVerdictPrefix(verdictText) || verdictText);

  const summaryLines: string[] = [];
  const seen = new Set<string>();
  const addUnique = (target: string[], raw: string | undefined, skipVerdict = false) => {
    for (const line of splitCleanLines(raw)) {
      const k = norm(line);
      if (!k || seen.has(k) || (skipVerdict && verdictCarriesConclusion && k === verdictNorm)) continue;
      seen.add(k);
      target.push(line);
    }
  };

  for (const cand of candidates) {
    if (!cand) continue;
    addUnique(summaryLines, cand, true);
    if (summaryLines.length) {
      if (summaryLines.length === 1 && usableText(row?.detail) && cand !== row?.detail) addUnique(summaryLines, row?.detail, true);
      break;
    }
  }

  // 3. Evidence & caveats.
  const evidence: string[] = [];
  const caveats: string[] = [];
  const addCaveat = (raw: string | undefined) => {
    const c = cleanInline(raw ?? "");
    const k = norm(c);
    if (c && k && !seen.has(k)) {
      seen.add(k);
      caveats.push(c);
    }
  };
  const fmtGap = (crit: string, detail?: string) => {
    const d = detail ? cleanInline(detail) : "";
    return d ? `${crit} (${d})` : crit;
  };

  for (const e of checks) {
    if (e.mark === "met" && e.evidence) addUnique(evidence, e.evidence);
    else if (e.mark === "missing") addCaveat(fmtGap(e.criterion, e.evidence));
  }
  for (const e of briefRes?.criteria ?? []) {
    if (e.state === "met" && e.evidence) addUnique(evidence, e.evidence);
    else if (e.state === "not_met") addCaveat(fmtGap(e.criterion, e.evidence));
    else if (e.state === "dropped") addCaveat(fmtGap(e.criterion, e.change));
  }
  for (const x of briefRes?.also_done ?? []) addUnique(evidence, x);
  if (sup?.auto_review && (sup.auto_review.state === "blocking" || sup.auto_review.state === "failed")) addCaveat(autoReviewLine(sup));
  const held = todo ? heldDelivery(todo) : null;
  if (held?.gate) addCaveat(held.gate);

  // 4. Assemble lines & bounded preview.
  const lines: ReviewConclusionLine[] = summaryLines.map((text) => ({ kind: "summary", text }));
  const count = checkCount(sup);
  if (evidence.length) {
    const prefix = count ? `${t("assistant-brief.conclusion_criteria_met", { count })} · ` : "";
    lines.push({ kind: "evidence", text: t("assistant-brief.conclusion_evidence", { text: `${prefix}${evidence.slice(0, 2).join(" · ")}` }) });
    for (const extra of evidence.slice(2)) lines.push({ kind: "evidence", text: extra });
  } else if (count && (summaryLines.length || caveats.length)) {
    lines.push({ kind: "evidence", text: t("assistant-brief.conclusion_criteria_met", { count }) });
  }
  for (const c of caveats) lines.push({ kind: "caveat", text: t("assistant-brief.conclusion_caveat", { text: c }) });

  const { previewLines, collapsible } = buildPreview(lines);
  const empty = lines.length === 0 && !verdictCarriesConclusion;
  const oneLine = lines[0]?.text ?? (verdictCarriesConclusion ? verdictText : undefined);

  return { lines, previewLines, collapsible, oneLine, empty, verdictCarriesConclusion, links };
}
