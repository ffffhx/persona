const bridge = () => window.persona;

const EXPAND_STORAGE_KEY = "ttftwatch.expandedFamilies.v1";
const LOW_SAMPLE_THRESHOLD = 5;

const FAMILY_DEFS = [
  { id: "gpt", label: "GPT", order: 1 },
  { id: "gemini", label: "Gemini", order: 2 },
  { id: "claude", label: "Claude", order: 3 },
  { id: "deepseek", label: "DeepSeek", order: 4 },
  { id: "other", label: "其他", order: 5 },
];

const FAMILY_BY_ID = new Map(FAMILY_DEFS.map((f) => [f.id, f]));

function loadPersistedExpandedFamilies() {
  try {
    const raw = globalThis.localStorage?.getItem(EXPAND_STORAGE_KEY);
    if (!raw) return new Set();
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return new Set();
    return new Set(parsed.filter((id) => typeof id === "string" && FAMILY_BY_ID.has(id)));
  } catch {
    return new Set();
  }
}

function savePersistedExpandedFamilies(set) {
  try {
    globalThis.localStorage?.setItem(EXPAND_STORAGE_KEY, JSON.stringify([...set]));
  } catch {
    // Ignore storage errors in sandboxed frames or private browsing.
  }
}

const state = {
  range: "7d",
  metric: "both", // both | ttft | tps
  view: "model", // model | proxy
  includeLegacy: false,
  sourceFilter: "", // legacy alias kept in sync with accountFilter
  familyFilter: "", // "" | gpt | gemini | claude | deepseek | other
  accountFilter: "",
  proxyFilter: "",
  searchQuery: "",
  hideLowSample: false,
  expandedFamilies: loadPersistedExpandedFamilies(),
  hourModel: "",
  hourProxy: "",
  summary: null,
};

function esc(s) {
  return String(s ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

function finitePositive(v) {
  const n = Number(v);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

function finiteCount(v) {
  const n = Number(v);
  return Number.isFinite(n) && n > 0 ? Math.round(n) : 0;
}

function fmtMS(ms) {
  const v = finitePositive(ms);
  if (!v) return "—";
  if (v >= 1000) return `${(v / 1000).toFixed(2)}s`;
  return `${Math.round(v)}ms`;
}

function fmtTPS(v) {
  const n = finitePositive(v);
  if (!n) return "—";
  return `${n.toFixed(1)} tok/s`;
}

function latencyClass(ms) {
  const v = finitePositive(ms);
  if (!v) return "";
  if (v < 900) return "fast";
  if (v < 2000) return "mid";
  return "slow";
}

function latencyTag(ms) {
  const v = finitePositive(ms);
  if (!v) return "";
  if (v < 900) return "tag-positive";
  if (v < 2000) return "tag-caution";
  return "tag-danger";
}

function sourceToneClass(tone) {
  switch (tone) {
    case "company":
      return "tag-company";
    case "personal":
      return "tag-personal";
    case "agy":
      return "tag-agy";
    case "claude":
      return "tag-claude";
    case "hub":
      return "tag-hub";
    default:
      return "tag-unknown";
  }
}

function codexSourceSuffix(item) {
  if (!item) return "";
  const tone = String(item.source_tone || "").trim().toLowerCase();
  const key = String(item.source_key || "").trim().toLowerCase();
  const label = String(item.source_label || "").trim();
  const rawModel = String(item.model || "").trim().toLowerCase();
  const dispModel = String(item.display_model || "").trim();
  if (
    tone === "unknown" ||
    key === "codex-legacy" ||
    label === "未知来源" ||
    rawModel === "codex" ||
    dispModel.includes("(")
  ) {
    return "";
  }
  if (tone === "personal" || label === "个人 Codex" || key === "codex-personal" || key === "codex") {
    return "personal";
  }
  if (tone === "company" || label === "公司 Codex" || key === "codex-company") {
    return "company";
  }
  return "";
}

function appendModelSuffix(modelName, suffix) {
  const base = String(modelName || "").trim();
  if (!base || !suffix) return base;
  const tail = `-${suffix}`;
  if (base.toLowerCase().endsWith(tail)) return base;
  return `${base}${tail}`;
}

function formatModelDisplayName(item) {
  if (!item) return "";
  const base = String(item.display_model || item.model || "").trim();
  const suffix = codexSourceSuffix(item);
  return suffix ? appendModelSuffix(base, suffix) : base;
}

function formatModelWithSourceLabel(model, sourceLabel) {
  const base = String(model || "").trim();
  const label = String(sourceLabel || "").trim();
  if (!base) return "";
  if (base.toLowerCase() !== "codex" && !base.includes("(")) {
    if (label === "个人 Codex") return appendModelSuffix(base, "personal");
    if (label === "公司 Codex") return appendModelSuffix(base, "company");
  }
  return label ? `${label} · ${base}` : base;
}

function formatDominantModelLabel(summary) {
  const raw = String(summary?.tps_dominant_model || "").trim();
  if (!raw) return "";
  const entry = (summary?.top_model_tps || []).find(
    (m) => m.model === raw || (m.source_label && `${m.source_label} · ${m.model}` === raw),
  );
  if (entry) {
    return codexSourceSuffix(entry)
      ? formatModelDisplayName(entry)
      : formatModelWithSourceLabel(entry.model, entry.source_label);
  }
  const sepIdx = raw.indexOf(" · ");
  if (sepIdx > 0) {
    return formatModelWithSourceLabel(raw.slice(sepIdx + 3), raw.slice(0, sepIdx));
  }
  return raw;
}

function formatHourModelOptionLabel(item) {
  const displayName = formatModelDisplayName(item);
  if (codexSourceSuffix(item)) {
    return displayName;
  }
  return item?.source_label ? `[${item.source_label}] ${displayName}` : displayName;
}

function normalizeModelTokenForFamily(raw) {
  let s = String(raw || "").trim().toLowerCase();
  if (!s) return "";
  // Strip namespace prefixes like "openai/gpt-5" or "google/gemini-2.5-pro".
  const slashIdx = s.lastIndexOf("/");
  if (slashIdx >= 0 && slashIdx < s.length - 1) {
    s = s.slice(slashIdx + 1).trim();
  }
  // Strip leading plan/provider colon prefixes like "team-plan:62:gpt-6.3-astra" or "openai:gpt-5".
  const colonIdx = s.lastIndexOf(":");
  if (colonIdx >= 0 && colonIdx < s.length - 1) {
    const tail = s.slice(colonIdx + 1).trim();
    if (tail) s = tail;
  }
  return s;
}

function classifyModelFamily(itemOrName) {
  const raw =
    typeof itemOrName === "string"
      ? itemOrName
      : String(itemOrName?.model || itemOrName?.display_model || "");
  const token = normalizeModelTokenForFamily(raw);
  if (/^(?:gpt(?:[-_.\s]|$)|o[134](?:[-_.\s]|$)|codex(?:[-_.\s(]|$))/i.test(token)) {
    return FAMILY_BY_ID.get("gpt");
  }
  if (/^gemini(?:[-_.\s]|$)/i.test(token)) {
    return FAMILY_BY_ID.get("gemini");
  }
  if (/^claude(?:[-_.\s]|$)/i.test(token)) {
    return FAMILY_BY_ID.get("claude");
  }
  if (/^deepseek(?:[-_.\s]|$)/i.test(token)) {
    return FAMILY_BY_ID.get("deepseek");
  }
  return FAMILY_BY_ID.get("other");
}

function extractAccountOption(item) {
  if (!item) return { key: "unknown", label: "未知来源" };
  const tone = String(item.source_tone || "").trim().toLowerCase();
  const detail = String(item.source_detail || "").trim();
  const label = String(item.source_label || (item.hub ? "Hub AI" : "")).trim();
  const sourceKey = String(item.source_key || "").trim();

  if (detail && tone !== "unknown" && !detail.toLowerCase().startsWith("launcher.")) {
    return { key: detail, label: detail };
  }
  if (label) {
    return { key: sourceKey || label, label };
  }
  if (sourceKey) {
    return { key: sourceKey, label: sourceKey };
  }
  return { key: "unknown", label: "未知来源" };
}

function matchesAccountFilter(item, filterVal) {
  if (!filterVal) return true;
  const opt = extractAccountOption(item);
  if (opt.key === filterVal || opt.label === filterVal) return true;
  if (item?.source_key && item.source_key === filterVal) return true;
  if (item?.source_detail && item.source_detail === filterVal) return true;
  if (item?.source_label && item.source_label === filterVal) return true;
  return false;
}

function weightedAverage(items, valueFn, weightFn) {
  let num = 0;
  let den = 0;
  for (const it of items) {
    const val = finitePositive(valueFn(it));
    const w = finitePositive(weightFn(it));
    if (val > 0 && w > 0) {
      num += val * w;
      den += w;
    }
  }
  return den > 0 ? num / den : 0;
}

function recomputeVariantFromProxies(modelItem, matchedProxies) {
  const allProxies = modelItem.proxies || [];
  if (matchedProxies.length === allProxies.length && allProxies.length > 0) {
    return {
      ...modelItem,
      proxies: matchedProxies,
    };
  }
  if (matchedProxies.length === 1) {
    const p = matchedProxies[0];
    const count = finiteCount(p.count);
    const tpsP50 = finitePositive(p.tps_p50);
    const tpsP95 = finitePositive(p.tps_p95);
    const tpsCount = finiteCount(p.tps_count) || (tpsP50 > 0 ? count : 0);
    return {
      ...modelItem,
      count,
      p50_ms: Math.round(finitePositive(p.p50_ms)),
      p95_ms: Math.round(finitePositive(p.p95_ms)),
      tps_p50: tpsP50,
      tps_p95: tpsP95,
      tps_count: tpsCount,
      proxies: matchedProxies,
    };
  }
  const count = matchedProxies.reduce((acc, p) => acc + finiteCount(p.count), 0);
  const p50 = Math.round(weightedAverage(matchedProxies, (p) => p.p50_ms, (p) => finiteCount(p.count)));
  const rawP95 = Math.round(weightedAverage(matchedProxies, (p) => p.p95_ms, (p) => finiteCount(p.count)));
  const p95 = rawP95 > 0 ? Math.max(rawP95, p50) : 0;
  const tpsWeight = (p) => finiteCount(p.tps_count) || (finitePositive(p.tps_p50) > 0 ? finiteCount(p.count) : 0);
  const tpsCount = matchedProxies.reduce((acc, p) => acc + tpsWeight(p), 0);
  const tpsP50 = weightedAverage(matchedProxies, (p) => p.tps_p50, tpsWeight);
  const tpsP95 = weightedAverage(matchedProxies, (p) => p.tps_p95, tpsWeight);
  return {
    ...modelItem,
    count,
    p50_ms: p50,
    p95_ms: p95,
    tps_p50: tpsP50,
    tps_p95: tpsP95,
    tps_count: tpsCount,
    proxies: matchedProxies,
  };
}

function aggregateFamilyMetrics(variants) {
  const list = Array.isArray(variants) ? variants : [];
  const count = list.reduce((acc, v) => acc + finiteCount(v.count), 0);
  const ttftP50 = Math.round(weightedAverage(list, (v) => v.p50_ms, (v) => finiteCount(v.count)));
  const rawP95 = Math.round(weightedAverage(list, (v) => v.p95_ms, (v) => finiteCount(v.count)));
  const ttftP95 = rawP95 > 0 ? Math.max(rawP95, ttftP50) : 0;
  const tpsWeight = (v) => {
    const tc = finiteCount(v.tps_count);
    if (tc > 0) return tc;
    return finitePositive(v.tps_p50) > 0 ? finiteCount(v.count) : 0;
  };
  const tpsCount = list.reduce((acc, v) => acc + tpsWeight(v), 0);
  const tpsP50 = weightedAverage(list, (v) => v.tps_p50, tpsWeight);
  const hasEgressMismatch = list.some((v) => (v.proxies || []).some((p) => Boolean(p.egress_mismatch)));
  return {
    variant_count: list.length,
    count,
    ttft_p50_ms: ttftP50,
    ttft_p95_ms: ttftP95,
    tps_count: tpsCount,
    tps_p50: tpsP50,
    has_egress_mismatch: hasEgressMismatch,
  };
}

function buildModelSearchText(item, family) {
  return [
    item.model,
    item.display_model,
    formatModelDisplayName(item),
    family.id,
    family.label,
    item.source_label,
    item.source_detail,
    item.source_key,
    item.precision,
  ]
    .filter(Boolean)
    .join(" ")
    .toLowerCase();
}

function buildProxySearchText(p) {
  return [p.proxy_node, p.region, p.egress_ip, p.routing, p.egress_mismatch_note]
    .filter(Boolean)
    .join(" ")
    .toLowerCase();
}

function getEffectiveAccountFilter() {
  return state.accountFilter || state.sourceFilter || "";
}

function hasActiveFilters() {
  return Boolean(
    state.familyFilter ||
      getEffectiveAccountFilter() ||
      state.proxyFilter ||
      String(state.searchQuery || "").trim() ||
      state.hideLowSample,
  );
}

function filterModels(rawModels, options = {}) {
  const familyFilter = options.familyFilter ?? state.familyFilter;
  const accountFilter = options.accountFilter ?? getEffectiveAccountFilter();
  const proxyFilter = options.proxyFilter ?? state.proxyFilter;
  const searchQuery = String(options.searchQuery ?? state.searchQuery ?? "").trim().toLowerCase();
  const hideLowSample = Boolean(options.hideLowSample ?? state.hideLowSample);
  const minSamples = options.minSamples ?? LOW_SAMPLE_THRESHOLD;

  const tokens = searchQuery ? searchQuery.split(/\s+/).filter(Boolean) : [];
  const afterDimFilters = [];

  for (const m of rawModels || []) {
    const family = classifyModelFamily(m);
    if (familyFilter && family.id !== familyFilter) continue;
    if (accountFilter && !matchesAccountFilter(m, accountFilter)) continue;

    let proxies = Array.isArray(m.proxies) ? m.proxies : [];
    if (proxyFilter) {
      proxies = proxies.filter((p) => p.proxy_node === proxyFilter);
      if (proxies.length === 0) continue;
    }

    if (tokens.length > 0) {
      const modelText = buildModelSearchText(m, family);
      const modelOnlyMatch = tokens.every((tok) => modelText.includes(tok));
      if (!modelOnlyMatch) {
        const matchedProxies = proxies.filter((p) => {
          const combined = `${modelText} ${buildProxySearchText(p)}`;
          return tokens.every((tok) => combined.includes(tok));
        });
        if (matchedProxies.length === 0) continue;
        proxies = matchedProxies;
      }
    }

    const effective = recomputeVariantFromProxies(m, proxies);
    afterDimFilters.push(effective);
  }

  let hiddenLowSampleCount = 0;
  const variants = [];
  for (const v of afterDimFilters) {
    if (hideLowSample && finiteCount(v.count) < minSamples) {
      hiddenLowSampleCount += 1;
      continue;
    }
    variants.push(v);
  }

  return {
    variants,
    hiddenLowSampleCount,
    totalBeforeLowSample: afterDimFilters.length,
  };
}

function groupModelsByFamily(variants) {
  const buckets = new Map();
  for (const v of variants || []) {
    const fam = classifyModelFamily(v);
    if (!buckets.has(fam.id)) {
      buckets.set(fam.id, { family: fam, variants: [] });
    }
    buckets.get(fam.id).variants.push(v);
  }

  const groups = [];
  for (const { family, variants: list } of buckets.values()) {
    list.sort((a, b) => {
      const countDiff = finiteCount(b.count) - finiteCount(a.count);
      if (countDiff !== 0) return countDiff;
      const aP50 = finitePositive(a.p50_ms) || Number.MAX_SAFE_INTEGER;
      const bP50 = finitePositive(b.p50_ms) || Number.MAX_SAFE_INTEGER;
      if (aP50 !== bP50) return aP50 - bP50;
      return formatModelDisplayName(a).localeCompare(formatModelDisplayName(b));
    });
    const metrics = aggregateFamilyMetrics(list);
    groups.push({
      id: family.id,
      label: family.label,
      order: family.order,
      variants: list,
      ...metrics,
    });
  }

  groups.sort((a, b) => {
    const countDiff = b.count - a.count;
    if (countDiff !== 0) return countDiff;
    return a.order - b.order;
  });

  return groups;
}

function extractFilterMetadata(summary) {
  const rawModels = summary?.by_model || [];
  const familyTotals = new Map();
  const accountTotals = new Map();
  const proxyTotals = new Map();

  for (const m of rawModels) {
    const fam = classifyModelFamily(m);
    const fPrev = familyTotals.get(fam.id) || { id: fam.id, label: fam.label, order: fam.order, count: 0, variants: 0 };
    fPrev.count += finiteCount(m.count);
    fPrev.variants += 1;
    familyTotals.set(fam.id, fPrev);

    const acc = extractAccountOption(m);
    const aPrev = accountTotals.get(acc.key) || { key: acc.key, label: acc.label, count: 0 };
    aPrev.count += finiteCount(m.count);
    accountTotals.set(acc.key, aPrev);

    for (const p of m.proxies || []) {
      const node = String(p.proxy_node || "").trim();
      if (!node) continue;
      const pPrev = proxyTotals.get(node) || { proxy_node: node, count: 0 };
      pPrev.count += finiteCount(p.count);
      proxyTotals.set(node, pPrev);
    }
  }

  if (proxyTotals.size === 0) {
    for (const p of summary?.by_proxy || []) {
      const node = String(p.proxy_node || "").trim();
      if (!node) continue;
      proxyTotals.set(node, { proxy_node: node, count: finiteCount(p.count) });
    }
  }

  const families = [...familyTotals.values()].sort((a, b) => b.count - a.count || a.order - b.order);
  const accounts = [...accountTotals.values()].sort((a, b) => b.count - a.count || a.label.localeCompare(b.label));
  const proxies = [...proxyTotals.values()].sort((a, b) => b.count - a.count || a.proxy_node.localeCompare(b.proxy_node));

  return {
    families,
    accounts,
    proxies,
    totalSamples: rawModels.reduce((acc, m) => acc + finiteCount(m.count), 0),
  };
}

function isFamilyExpanded(familyId) {
  return state.expandedFamilies.has(familyId);
}

function toggleFamilyExpanded(familyId) {
  if (!FAMILY_BY_ID.has(familyId)) return;
  if (state.expandedFamilies.has(familyId)) {
    state.expandedFamilies.delete(familyId);
  } else {
    state.expandedFamilies.add(familyId);
  }
  savePersistedExpandedFamilies(state.expandedFamilies);
}

function setAllFamiliesExpanded(familyIds, expand) {
  for (const id of familyIds) {
    if (!FAMILY_BY_ID.has(id)) continue;
    if (expand) state.expandedFamilies.add(id);
    else state.expandedFamilies.delete(id);
  }
  savePersistedExpandedFamilies(state.expandedFamilies);
}

function resetAllFilters() {
  state.familyFilter = "";
  state.accountFilter = "";
  state.sourceFilter = "";
  state.proxyFilter = "";
  state.searchQuery = "";
  state.hideLowSample = false;
}

function renderSourceBadges(item) {
  const suffix = codexSourceSuffix(item);
  const label = item.source_label || (item.hub ? "Hub AI" : "未知来源");
  const tone = sourceToneClass(item.source_tone || (item.hub ? "hub" : "unknown"));
  const detail = item.source_detail && item.source_detail !== label ? item.source_detail : "";
  const titleAttr = detail ? ` title="${esc(detail)}"` : "";
  let html = "";
  if (!suffix) {
    html += `<span class="tag ${tone}"${titleAttr}>${esc(label)}</span>`;
  }
  if (detail && item.source_tone !== "unknown") {
    html += `<span class="tag tag-detail">${esc(detail)}</span>`;
  }
  return html;
}

function renderRoutingTags(p) {
  const parts = [];
  if (p.active) {
    parts.push(`<span class="tag tag-accent">当前</span>`);
  }
  if (p.routing === "direct") {
    if (String(p.proxy_node || "").includes("公司内网")) {
      parts.push(`<span class="tag tag-company">公司内网</span>`);
    } else {
      parts.push(`<span class="tag">直连</span>`);
    }
  }
  if (p.egress_mismatch) {
    parts.push(
      `<span class="tag tag-caution" title="${esc(p.egress_mismatch_note || "代理节点名与实测出口地区不一致")}">⚠ 出口地区不符</span>`,
    );
  }
  return parts.join(" ");
}

function formatEndpointMeta(p) {
  const parts = [];
  if (p.egress_ip) parts.push(esc(p.egress_ip));
  if (p.region) parts.push(esc(p.region));
  if (parts.length === 0) {
    return p.routing === "direct" ? "直连通道（未记录外网 IP）" : "未探测到出口 IP";
  }
  return parts.join(" · ");
}

function showToast(msg) {
  const root = document.getElementById("toast-root");
  if (!root || !msg) return;
  const el = document.createElement("div");
  el.className = "toast";
  el.textContent = msg;
  root.appendChild(el);
  setTimeout(() => el.remove(), 3000);
}

function applyTheme() {
  document.body.classList.toggle("dark", Boolean(bridge()?.theme?.dark));
}

async function loadSummary() {
  state.summary = await bridge().data.query("summary", {
    range: state.range,
    model: state.hourModel,
    proxy: state.hourProxy,
    include_legacy: state.includeLegacy,
  });
  render();
}

function render() {
  const s = state.summary;
  if (!s) return;

  const zoneEl = document.getElementById("zone-pill");
  if (zoneEl) zoneEl.textContent = `${s.range} · ${s.zone}`;

  document.querySelectorAll("#range-group .seg-btn").forEach((b) => b.classList.toggle("active", b.dataset.range === state.range));
  document.querySelectorAll("#metric-group .seg-btn").forEach((b) => b.classList.toggle("active", b.dataset.metric === state.metric));
  document.querySelectorAll("#view-group .seg-btn").forEach((b) => b.classList.toggle("active", b.dataset.view === state.view));

  renderEgress(s.active_egress);
  renderKPIs(s);
  renderHourChart(s);
  renderPrecisionPills(s);
  const filteredResult = renderFilterBar(s);
  renderMatrix(s, filteredResult);
}

function renderEgress(eg) {
  const el = document.getElementById("egress-banner");
  if (!el) return;
  if (!eg) {
    el.classList.add("hidden");
    return;
  }
  el.classList.remove("hidden");
  el.innerHTML = `
    <span class="tag tag-accent">当前活跃出口</span>
    <strong>${esc(eg.proxy_node)}</strong>
    ${eg.egress_ip ? `<span>IP ${esc(eg.egress_ip)}</span>` : ""}
    ${eg.region ? `<span class="tag">${esc(eg.region)}</span>` : ""}
    ${eg.egress_mismatch ? `<span class="tag tag-caution" title="${esc(eg.egress_mismatch_note || "")}">⚠ 地区不符</span>` : ""}
    ${eg.client ? `<span>客户端: ${esc(eg.client)} (${esc(eg.routing_mode || eg.routing)})</span>` : ""}
    ${eg.direct_egress_ip ? `<span style="color:var(--ink-3)">直连: ${esc(eg.direct_egress_ip)}${eg.direct_region ? ` · ${esc(eg.direct_region)}` : ""}</span>` : ""}
    ${eg.machine_name ? `<span style="color:var(--ink-3)">机器: ${esc(eg.machine_name)}</span>` : ""}
  `;
}

function renderKPIs(s) {
  const el = document.getElementById("kpi-strip");
  if (!el) return;
  const fp = s.fastest_proxy;
  const ms = s.model_spread;
  const fastName = ms ? formatModelWithSourceLabel(ms.fastest_model, ms.fastest_source) : "";
  const slowName = ms ? formatModelWithSourceLabel(ms.slowest_model, ms.slowest_source) : "";
  const useCodingTPS = Number(s.coding_median_tps || 0) > 0;
  const tpsLabel = useCodingTPS ? "编码模型中位速度 (TPS)" : "流式生成中位速度 (TPS)";
  const tpsValue = useCodingTPS ? fmtTPS(s.coding_median_tps) : fmtTPS(s.median_tps);
  const topParts = (s.top_model_tps || [])
    .slice(0, 3)
    .map((m) => `${formatModelDisplayName(m)} ${m.tps_p50.toFixed(1)}/s (${m.share_pct}%)`);
  const dominantModelLabel = formatDominantModelLabel(s);
  let tpsSub = `${s.tps_sample_count || 0} / ${s.sample_count || 0} 条含 TPS`;
  if (useCodingTPS) {
    tpsSub = `编码 ${s.coding_tps_sample_count || 0} 条`;
    if (s.tps_dominant_model && s.tps_dominant_share_pct >= 50) {
      tpsSub += ` · 总中位 ${fmtTPS(s.median_tps)}（${dominantModelLabel} 占 ${s.tps_dominant_share_pct}%）`;
    } else if (topParts.length > 0) {
      tpsSub += ` · ${topParts.join(" / ")}`;
    }
  } else if (topParts.length > 0) {
    tpsSub += ` · ${topParts.join(" / ")}`;
  }
  const fpSub = fp
    ? `${esc(fp.proxy_node)} (n=${fp.count || 0})${fp.vs_avg_pct > 0 ? ` · 同模型比均值快 ${fp.vs_avg_pct}%` : ""}`
    : "需有效 IP 代理节点样本 ≥ 20";
  const spreadSub = ms
    ? `${esc(fastName)} (${fmtMS(ms.fastest_p50_ms)}, n=${ms.fastest_count || 0}) vs ${esc(slowName)} (${fmtMS(ms.slowest_p50_ms)}, n=${ms.slowest_count || 0})${ms.precision ? ` · ${esc(ms.precision)}` : ""}`
    : "需 ≥ 2 个同精度 L1/L2 模型 (n ≥ 20)";
  const sampleSub = `${(s.by_model || []).length} 个来源×模型 · ${(s.by_proxy || []).length} 个出口${s.excluded_legacy_count > 0 ? ` · 已隐藏 ${s.excluded_legacy_count} 条 L3` : ""}`;
  el.innerHTML = `
    <article class="kpi-card">
      <div class="kpi-label">最快代理节点 (P50)</div>
      <div class="kpi-value positive">${fp ? fmtMS(fp.p50_ms) : "—"}</div>
      <div class="kpi-sub">${fpSub}</div>
    </article>
    <article class="kpi-card" title="流式生成速度（tok/s），按输出 token 与流式生成耗时计算，部分模型/来源可能包含思考（reasoning）token">
      <div class="kpi-label">${tpsLabel}</div>
      <div class="kpi-value accent">${tpsValue}</div>
      <div class="kpi-sub">${esc(tpsSub)}</div>
    </article>
    <article class="kpi-card">
      <div class="kpi-label">模型延迟差距</div>
      <div class="kpi-value">${ms ? `${ms.ratio.toFixed(1)}×` : "—"}</div>
      <div class="kpi-sub">${spreadSub}</div>
    </article>
    <article class="kpi-card">
      <div class="kpi-label">窗口总样本</div>
      <div class="kpi-value">${s.sample_count || 0}</div>
      <div class="kpi-sub">${esc(sampleSub)}</div>
    </article>
  `;
}

function renderHourChart(s) {
  const el = document.getElementById("hour-card");
  if (!el) return;
  const byHour = new Map((s.by_hour || []).map((h) => [h.hour, h]));
  const modelOptions = (s.by_model || []).map((m) => ({
    value: m.source_key ? `${m.source_key}::${m.model}` : m.model,
    label: formatHourModelOptionLabel(m),
  }));
  const proxyNames = [...new Set((s.by_proxy || []).map((p) => p.proxy_node))];

  const useTPS = state.metric === "tps";
  const vals = [];
  for (let h = 0; h < 24; h++) {
    const row = byHour.get(h);
    if (row) vals.push(useTPS ? row.tps_p50 || 0 : row.p50_ms || 0);
  }
  const maxV = Math.max(1, ...vals);

  const w = 720;
  const hPx = 140;
  const padB = 22;
  const padT = 14;
  const colW = w / 24;

  let bars = "";
  for (let h = 0; h < 24; h++) {
    const row = byHour.get(h);
    const val = row ? (useTPS ? row.tps_p50 || 0 : row.p50_ms || 0) : 0;
    const barH = val > 0 ? Math.max(4, (val / maxV) * (hPx - padB - padT)) : 2;
    const x = h * colW + 4;
    const y = hPx - padB - barH;
    const fill = val === 0 ? "rgba(128,128,128,0.16)" : useTPS ? "#4f46e5" : val < 900 ? "#15803d" : val < 2000 ? "#c97a16" : "#d93848";
    const label = h % 3 === 0 ? `<text x="${(h * colW + colW / 2).toFixed(1)}" y="${hPx - 5}" text-anchor="middle" font-size="10" fill="currentColor" opacity="0.55">${String(h).padStart(2, "0")}</text>` : "";
    bars += `<rect x="${x.toFixed(1)}" y="${y.toFixed(1)}" width="${(colW - 8).toFixed(1)}" height="${barH.toFixed(1)}" rx="3" fill="${fill}"><title>${String(h).padStart(2, "0")}:00 · ${row ? (useTPS ? fmtTPS(row.tps_p50) : fmtMS(row.p50_ms)) + " (n=" + row.count + ")" : "无样本"}</title></rect>${label}`;
  }

  el.innerHTML = `
    <div class="hour-head">
      <h2 class="hour-title">24 小时分布（${useTPS ? "TPS P50" : "TTFT P50"}）</h2>
      <div class="header-actions">
        <select id="hour-model-sel" class="select" aria-label="按模型筛选时段">
          <option value="">全部来源与模型</option>
          ${modelOptions.map((o) => `<option value="${esc(o.value)}" ${state.hourModel === o.value ? "selected" : ""}>${esc(o.label)}</option>`).join("")}
        </select>
        <select id="hour-proxy-sel" class="select" aria-label="按代理筛选时段">
          <option value="">全部代理节点</option>
          ${proxyNames.map((p) => `<option value="${esc(p)}" ${state.hourProxy === p ? "selected" : ""}>${esc(p)}</option>`).join("")}
        </select>
      </div>
    </div>
    <svg class="hour-svg" viewBox="0 0 ${w} ${hPx}" role="img" aria-label="24小时性能分布图">${bars}</svg>
  `;

  document.getElementById("hour-model-sel")?.addEventListener("change", (e) => {
    state.hourModel = e.target.value;
    void loadSummary();
  });
  document.getElementById("hour-proxy-sel")?.addEventListener("change", (e) => {
    state.hourProxy = e.target.value;
    void loadSummary();
  });
}

function renderPrecisionPills(s) {
  const el = document.getElementById("precision-pills");
  if (!el) return;
  const counts = s.precision_counts || {};
  const labels = {
    stream_ttft: "L1 流式首字",
    first_item: "L2 首个条目",
    first_block: "L3 首块落盘",
  };
  const parts = Object.entries(labels)
    .filter(([k]) => counts[k] > 0)
    .map(([k, label]) => `<span class="tag">${label}: ${counts[k]}</span>`);
  if (s.excluded_legacy_count > 0 && !state.includeLegacy) {
    parts.push(`<button type="button" id="btn-toggle-legacy" class="filter-pill" title="默认隐藏历史 L3 首块落盘样本（不删原始数据），点击查看">含历史 L3 (${s.excluded_legacy_count})</button>`);
  } else if (state.includeLegacy) {
    parts.push(`<button type="button" id="btn-toggle-legacy" class="filter-pill active" title="当前已包含历史 L3 首块落盘样本，点击恢复默认隐藏">已含历史 L3</button>`);
  }
  el.innerHTML = parts.join("");
  document.getElementById("btn-toggle-legacy")?.addEventListener("click", () => {
    state.includeLegacy = !state.includeLegacy;
    void loadSummary();
  });
}

function renderFilterBar(s) {
  const panel = document.getElementById("filter-bar");
  const familyBar = document.getElementById("family-filter-bar");
  const accountSel = document.getElementById("filter-account");
  const proxySel = document.getElementById("filter-proxy");
  const searchInput = document.getElementById("filter-search");
  const searchClear = document.getElementById("btn-search-clear");
  const hideLowBtn = document.getElementById("btn-hide-low");
  const resetBtn = document.getElementById("btn-reset-filters");
  const expandControls = document.getElementById("expand-controls");
  const expandToggle = document.getElementById("btn-expand-toggle");
  const summaryEl = document.getElementById("filter-summary");

  const meta = extractFilterMetadata(s);

  // Gracefully clear stale selections after a time-range switch.
  if (state.familyFilter && !meta.families.some((f) => f.id === state.familyFilter)) {
    state.familyFilter = "";
  }
  const activeAccount = getEffectiveAccountFilter();
  if (
    activeAccount &&
    !meta.accounts.some((a) => a.key === activeAccount || a.label === activeAccount) &&
    !(s.by_model || []).some((m) => matchesAccountFilter(m, activeAccount))
  ) {
    state.accountFilter = "";
    state.sourceFilter = "";
  }
  if (state.proxyFilter && !meta.proxies.some((p) => p.proxy_node === state.proxyFilter)) {
    state.proxyFilter = "";
  }

  const filtered = filterModels(s.by_model || []);
  const groups = groupModelsByFamily(filtered.variants);

  if (panel) {
    panel.classList.toggle("hidden", !s.sample_count && (s.by_model || []).length === 0);
  }

  if (familyBar) {
    const items = [
      { id: "", label: "全部", count: meta.totalSamples || s.sample_count || 0 },
      ...meta.families.map((f) => ({ id: f.id, label: f.label, count: f.count })),
    ];
    familyBar.innerHTML = items
      .map(
        (it) =>
          `<button type="button" class="filter-pill ${state.familyFilter === it.id ? "active" : ""}" data-family="${esc(it.id)}" aria-pressed="${state.familyFilter === it.id ? "true" : "false"}">${it.id ? `<span class="family-dot family-${esc(it.id)}" aria-hidden="true"></span>` : ""}<span>${esc(it.label)}</span><span class="pill-count">${it.count}</span></button>`,
      )
      .join("");
    familyBar.querySelectorAll(".filter-pill").forEach((btn) => {
      btn.addEventListener("click", () => {
        const next = btn.dataset.family || "";
        state.familyFilter = next;
        if (next) {
          state.expandedFamilies.add(next);
          savePersistedExpandedFamilies(state.expandedFamilies);
        }
        render();
      });
    });
  }

  if (accountSel) {
    const currentAcc = getEffectiveAccountFilter();
    accountSel.innerHTML = [
      `<option value="">全部账号 / 来源</option>`,
      ...meta.accounts.map(
        (a) =>
          `<option value="${esc(a.key)}" ${currentAcc === a.key || currentAcc === a.label ? "selected" : ""}>${esc(a.label)} (${a.count})</option>`,
      ),
    ].join("");
    accountSel.value = currentAcc;
  }

  if (proxySel) {
    proxySel.innerHTML = [
      `<option value="">全部代理节点</option>`,
      ...meta.proxies.map(
        (p) =>
          `<option value="${esc(p.proxy_node)}" ${state.proxyFilter === p.proxy_node ? "selected" : ""}>${esc(p.proxy_node)} (${p.count})</option>`,
      ),
    ].join("");
    proxySel.value = state.proxyFilter;
  }

  if (searchInput && searchInput.value !== state.searchQuery) {
    searchInput.value = state.searchQuery;
  }
  if (searchClear) {
    searchClear.classList.toggle("hidden", !state.searchQuery);
  }

  if (hideLowBtn) {
    hideLowBtn.classList.toggle("active", Boolean(state.hideLowSample));
    hideLowBtn.setAttribute?.("aria-pressed", state.hideLowSample ? "true" : "false");
  }

  const active = hasActiveFilters();
  if (resetBtn) {
    resetBtn.classList.toggle("hidden", !active);
  }

  if (expandControls && expandToggle) {
    const showExpand = state.view === "model" && groups.length > 0;
    expandControls.classList.toggle("hidden", !showExpand);
    if (showExpand) {
      const visibleIds = groups.map((g) => g.id);
      const allExpanded = visibleIds.every((id) => isFamilyExpanded(id));
      expandToggle.textContent = allExpanded ? "全部收起" : "全部展开";
      expandToggle.dataset.mode = allExpanded ? "collapse" : "expand";
    }
  }

  if (summaryEl) {
    if (active) {
      const totalFilteredSamples = filtered.variants.reduce((acc, v) => acc + finiteCount(v.count), 0);
      const parts = [
        `筛选结果：${groups.length} 个家族 · ${filtered.variants.length} 个模型 · ${totalFilteredSamples} 次样本`,
      ];
      if (state.hideLowSample && filtered.hiddenLowSampleCount > 0) {
        parts.push(`已隐藏 ${filtered.hiddenLowSampleCount} 个低样本模型 (<${LOW_SAMPLE_THRESHOLD} 次)`);
      }
      summaryEl.textContent = parts.join(" · ");
      summaryEl.classList.remove("hidden");
    } else {
      summaryEl.textContent = "";
      summaryEl.classList.add("hidden");
    }
  }

  return { filtered, groups, meta };
}

function renderVariantCard(m, maxP50, showTTFT, showTPS) {
  const titleText = formatModelDisplayName(m);
  const rows = (m.proxies || [])
    .map((p) => {
      const pct = Math.min(100, Math.round((finitePositive(p.p50_ms) / maxP50) * 100));
      return `
        <tr>
          <td>
            <div><strong>${esc(p.proxy_node)}</strong> ${renderRoutingTags(p)}</div>
            <div class="sub-meta">${formatEndpointMeta(p)}</div>
            ${p.egress_mismatch && p.egress_mismatch_note ? `<div class="sub-warn">${esc(p.egress_mismatch_note)}</div>` : ""}
          </td>
          ${showTTFT ? `<td><span class="bar-wrap"><span class="bar-fill ${latencyClass(p.p50_ms)}" style="width:${pct}%"></span></span><strong>${fmtMS(p.p50_ms)}</strong></td><td>${fmtMS(p.p95_ms)}</td>` : ""}
          ${showTPS ? `<td><strong>${fmtTPS(p.tps_p50)}</strong></td><td>${fmtTPS(p.tps_p95)}</td>` : ""}
          <td>${finiteCount(p.count)}</td>
        </tr>
      `;
    })
    .join("");
  return `
    <article class="matrix-card variant-card" data-source-key="${esc(m.source_key || "")}" data-model="${esc(m.model)}">
      <div class="matrix-head">
        <h3 class="matrix-title">
          <span>${esc(titleText)}</span>
          ${renderSourceBadges(m)}
          <span class="tag">${esc(m.precision)}</span>
        </h3>
        <div class="stat-pills">
          ${showTTFT ? `<span class="tag ${latencyTag(m.p50_ms)}">TTFT P50 ${fmtMS(m.p50_ms)}</span><span class="tag">P95 ${fmtMS(m.p95_ms)}</span>` : ""}
          ${showTPS && finitePositive(m.tps_p50) > 0 ? `<span class="tag tag-accent">TPS P50 ${fmtTPS(m.tps_p50)}</span>` : ""}
          <span class="tag">${finiteCount(m.count)} 次</span>
        </div>
      </div>
      <table class="sub-table">
        <thead>
          <tr>
            <th>代理出口节点</th>
            ${showTTFT ? `<th>TTFT P50</th><th>TTFT P95</th>` : ""}
            ${showTPS ? `<th title="流式生成速度（tok/s），部分模型/来源可能包含思考（reasoning）token">TPS P50</th><th title="流式生成速度（tok/s），部分模型/来源可能包含思考（reasoning）token">TPS P95</th>` : ""}
            <th>样本数</th>
          </tr>
        </thead>
        <tbody>${rows}</tbody>
      </table>
    </article>
  `;
}

function renderFilteredEmptyState(root) {
  root.innerHTML = `
    <div class="empty-box">
      <div>当前筛选条件下暂无匹配的模型数据。</div>
      <div class="empty-actions">
        <button type="button" id="btn-empty-reset" class="btn btn-compact">重置筛选</button>
      </div>
    </div>
  `;
  document.getElementById("btn-empty-reset")?.addEventListener("click", () => {
    resetAllFilters();
    render();
  });
}

function renderMatrix(s, precomputed) {
  const root = document.getElementById("matrix-region");
  if (!root) return;
  if (!s.sample_count) {
    const legacyHint = s.excluded_legacy_count > 0
      ? `（另有 ${s.excluded_legacy_count} 条历史 L3 首块落盘样本已默认隐藏，可点上方「含历史 L3」查看）`
      : "";
    root.innerHTML = `<div class="empty-box">当前窗口（${esc(s.range)}）暂无 L1/L2 TTFT/TPS 样本${legacyHint}。请在扩展设置中配置上报密钥并启动 ttft-reporter，或导入历史 model_ttft_samples 数据。</div>`;
    return;
  }

  const showTTFT = state.metric !== "tps";
  const showTPS = state.metric !== "ttft";
  const filtered = precomputed?.filtered || filterModels(s.by_model || []);
  const groups = precomputed?.groups || groupModelsByFamily(filtered.variants);

  if (state.view === "model") {
    if (groups.length === 0) {
      renderFilteredEmptyState(root);
      return;
    }

    const maxP50 = Math.max(
      500,
      ...filtered.variants.flatMap((m) => (m.proxies || []).map((p) => finitePositive(p.p50_ms))),
    );

    root.innerHTML = groups
      .map((group) => {
        const expanded = isFamilyExpanded(group.id);
        const bodyId = `family-body-${group.id}`;
        const childrenHtml = expanded
          ? group.variants.map((m) => renderVariantCard(m, maxP50, showTTFT, showTPS)).join("")
          : "";
        return `
          <section class="family-card ${expanded ? "expanded" : ""}" data-family-id="${esc(group.id)}">
            <button
              type="button"
              class="family-header"
              data-family-toggle="${esc(group.id)}"
              aria-expanded="${expanded ? "true" : "false"}"
              aria-controls="${esc(bodyId)}"
            >
              <div class="family-head-main">
                <svg class="family-chevron" viewBox="0 0 16 16" aria-hidden="true">
                  <path d="M6 3.5L10.5 8L6 12.5" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" />
                </svg>
                <span class="family-dot family-${esc(group.id)}" aria-hidden="true"></span>
                <span class="family-name">${esc(group.label)}</span>
                <span class="tag tag-subtle">${group.variant_count} 个模型</span>
                <span class="tag">${group.count} 次</span>
                ${group.has_egress_mismatch ? `<span class="tag tag-caution" title="该家族下存在出口地区不符样本">⚠ 地区不符</span>` : ""}
              </div>
              <div class="family-head-stats">
                ${showTTFT ? `<span class="tag ${latencyTag(group.ttft_p50_ms)}">TTFT P50 ${fmtMS(group.ttft_p50_ms)}</span><span class="tag">P95 ${fmtMS(group.ttft_p95_ms)}</span>` : ""}
                ${showTPS && group.tps_count > 0 && group.tps_p50 > 0 ? `<span class="tag tag-accent">TPS P50 ${fmtTPS(group.tps_p50)}</span>` : ""}
              </div>
            </button>
            <div id="${esc(bodyId)}" class="family-body" ${expanded ? "" : "hidden"}>
              ${childrenHtml}
            </div>
          </section>
        `;
      })
      .join("");

    root.querySelectorAll("[data-family-toggle]").forEach((btn) => {
      btn.addEventListener("click", () => {
        toggleFamilyExpanded(btn.dataset.familyToggle || "");
        render();
      });
    });
  } else {
    const accountFilter = getEffectiveAccountFilter();
    const searchTokens = String(state.searchQuery || "")
      .trim()
      .toLowerCase()
      .split(/\s+/)
      .filter(Boolean);

    const proxies = (s.by_proxy || [])
      .filter((p) => !state.proxyFilter || p.proxy_node === state.proxyFilter)
      .map((p) => {
        const proxyText = buildProxySearchText(p);
        const models = (p.models || []).filter((m) => {
          const fam = classifyModelFamily(m);
          if (state.familyFilter && fam.id !== state.familyFilter) return false;
          if (accountFilter && !matchesAccountFilter(m, accountFilter)) return false;
          if (state.hideLowSample && finiteCount(m.count) < LOW_SAMPLE_THRESHOLD) return false;
          if (searchTokens.length > 0) {
            const combined = `${buildModelSearchText(m, fam)} ${proxyText}`;
            if (!searchTokens.every((tok) => combined.includes(tok))) return false;
          }
          return true;
        });
        if (models.length === 0) return null;
        if (models.length === (p.models || []).length) {
          return { ...p, models };
        }
        const agg = aggregateFamilyMetrics(models);
        return {
          ...p,
          models,
          count: agg.count,
          p50_ms: agg.ttft_p50_ms,
          p95_ms: agg.ttft_p95_ms,
          tps_count: agg.tps_count,
          tps_p50: agg.tps_p50,
        };
      })
      .filter(Boolean);

    if (proxies.length === 0) {
      renderFilteredEmptyState(root);
      return;
    }

    const maxP50 = Math.max(500, ...proxies.flatMap((p) => p.models.map((m) => finitePositive(m.p50_ms))));
    root.innerHTML = proxies
      .map((p) => {
        const rows = p.models
          .map((m) => {
            const pct = Math.min(100, Math.round((finitePositive(m.p50_ms) / maxP50) * 100));
            const titleText = formatModelDisplayName(m);
            return `
              <tr>
                <td>
                  <strong>${esc(titleText)}</strong>
                  ${renderSourceBadges(m)}
                  <span class="tag">${esc(m.precision)}</span>
                </td>
                ${showTTFT ? `<td><span class="bar-wrap"><span class="bar-fill ${latencyClass(m.p50_ms)}" style="width:${pct}%"></span></span><strong>${fmtMS(m.p50_ms)}</strong></td><td>${fmtMS(m.p95_ms)}</td>` : ""}
                ${showTPS ? `<td><strong>${fmtTPS(m.tps_p50)}</strong></td><td>${fmtTPS(m.tps_p95)}</td>` : ""}
                <td>${finiteCount(m.count)}</td>
              </tr>
            `;
          })
          .join("");
        const showRegionBadge = Boolean(p.region && !(p.region === "公司内网" && String(p.proxy_node || "").includes("公司内网")));
        const ipOrRoutingLabel = p.egress_ip || (p.routing === "direct" ? "" : "未探测 IP");
        return `
          <article class="matrix-card">
            <div class="matrix-head">
              <h3 class="matrix-title">
                <span>${esc(p.proxy_node)}</span>
                ${renderRoutingTags(p)}
                ${showRegionBadge ? `<span class="tag">${esc(p.region)}</span>` : ""}
                ${ipOrRoutingLabel ? `<span class="tag">${esc(ipOrRoutingLabel)}</span>` : ""}
              </h3>
              <div class="stat-pills">
                ${showTTFT ? `<span class="tag ${latencyTag(p.p50_ms)}">TTFT P50 ${fmtMS(p.p50_ms)}</span><span class="tag">P95 ${fmtMS(p.p95_ms)}</span>` : ""}
                ${showTPS && finitePositive(p.tps_p50) > 0 ? `<span class="tag tag-accent">TPS P50 ${fmtTPS(p.tps_p50)}</span>` : ""}
                <span class="tag">${finiteCount(p.count)} 次</span>
              </div>
            </div>
            ${p.egress_mismatch && p.egress_mismatch_note ? `<div class="sub-warn" style="margin-bottom:8px">${esc(p.egress_mismatch_note)}</div>` : ""}
            <table class="sub-table">
              <thead>
                <tr>
                  <th>模型与来源</th>
                  ${showTTFT ? `<th>TTFT P50</th><th>TTFT P95</th>` : ""}
                  ${showTPS ? `<th title="流式生成速度（tok/s），部分模型/来源可能包含思考（reasoning）token">TPS P50</th><th title="流式生成速度（tok/s），部分模型/来源可能包含思考（reasoning）token">TPS P95</th>` : ""}
                  <th>样本数</th>
                </tr>
              </thead>
              <tbody>${rows}</tbody>
            </table>
          </article>
        `;
      })
      .join("");
  }
}

function init() {
  applyTheme();
  bridge()?.theme?.subscribe?.(() => applyTheme());
  bridge()?.events?.subscribe?.("ui.invalidate", () => void loadSummary());

  document.querySelectorAll("#range-group .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.range = btn.dataset.range;
      void loadSummary();
    });
  });

  document.querySelectorAll("#metric-group .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.metric = btn.dataset.metric;
      render();
    });
  });

  document.querySelectorAll("#view-group .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.view = btn.dataset.view;
      render();
    });
  });

  document.getElementById("filter-account")?.addEventListener("change", (e) => {
    state.accountFilter = e.target.value;
    state.sourceFilter = e.target.value;
    if (e.target.value && state.summary) {
      const { variants } = filterModels(state.summary.by_model || []);
      const groups = groupModelsByFamily(variants);
      if (groups.length === 1) {
        state.expandedFamilies.add(groups[0].id);
        savePersistedExpandedFamilies(state.expandedFamilies);
      }
    }
    render();
  });

  document.getElementById("filter-proxy")?.addEventListener("change", (e) => {
    state.proxyFilter = e.target.value;
    render();
  });

  document.getElementById("filter-search")?.addEventListener("input", (e) => {
    state.searchQuery = e.target.value;
    if (String(state.searchQuery || "").trim() && state.summary) {
      const { variants } = filterModels(state.summary.by_model || []);
      for (const g of groupModelsByFamily(variants)) {
        state.expandedFamilies.add(g.id);
      }
      savePersistedExpandedFamilies(state.expandedFamilies);
    }
    render();
  });

  document.getElementById("btn-search-clear")?.addEventListener("click", () => {
    state.searchQuery = "";
    render();
    document.getElementById("filter-search")?.focus?.();
  });

  document.getElementById("btn-hide-low")?.addEventListener("click", () => {
    state.hideLowSample = !state.hideLowSample;
    render();
  });

  document.getElementById("btn-reset-filters")?.addEventListener("click", () => {
    resetAllFilters();
    render();
  });

  document.getElementById("btn-expand-toggle")?.addEventListener("click", (e) => {
    if (!state.summary) return;
    const { variants } = filterModels(state.summary.by_model || []);
    const visibleIds = groupModelsByFamily(variants).map((g) => g.id);
    const shouldExpand = e.currentTarget?.dataset?.mode !== "collapse";
    setAllFamiliesExpanded(visibleIds, shouldExpand);
    render();
  });

  document.getElementById("btn-export")?.addEventListener("click", async () => {
    const data = await bridge().data.query("export_samples", {});
    const blob = new Blob([JSON.stringify(data, null, 2)], { type: "application/json" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = `ttftwatch-samples-${state.range}.json`;
    a.click();
    showToast("已导出全部 TTFT/TPS 采样 JSON");
  });

  document.getElementById("btn-prune")?.addEventListener("click", async () => {
    const res = await bridge().actions.invoke("prune", { range: state.range });
    if (res.data?.summary) state.summary = res.data.summary;
    showToast(res.toast || "清理完成");
    render();
  });

  void loadSummary();
}

init();
