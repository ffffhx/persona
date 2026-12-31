import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const DEFAULT_APP_JS_PATH = path.resolve(here, "..", "web", "privileged", "dashboard", "app.js");
const APP_JS_PATH = process.env.TTFTWATCH_APP_JS || DEFAULT_APP_JS_PATH;

function createElement(id = "") {
  const listeners = new Map();
  const classes = new Set();
  const attrs = new Map();
  return {
    id,
    innerHTML: "",
    textContent: "",
    value: "",
    dataset: {},
    classList: {
      add: (...c) => c.forEach((x) => classes.add(x)),
      remove: (...c) => c.forEach((x) => classes.delete(x)),
      toggle: (c, force) => {
        if (force === undefined) {
          if (classes.has(c)) classes.delete(c);
          else classes.add(c);
        } else if (force) {
          classes.add(c);
        } else {
          classes.delete(c);
        }
      },
      contains: (c) => classes.has(c),
    },
    setAttribute(k, v) {
      attrs.set(k, String(v));
    },
    getAttribute(k) {
      return attrs.has(k) ? attrs.get(k) : null;
    },
    addEventListener(evt, fn) {
      listeners.set(evt, fn);
    },
    dispatch(evt, eventObj = {}) {
      const fn = listeners.get(evt);
      if (fn) fn(eventObj);
    },
    querySelectorAll() {
      return [];
    },
    focus() {},
    appendChild() {},
    remove() {},
  };
}

function createMemoryStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem(k) {
      return map.has(k) ? map.get(k) : null;
    },
    setItem(k, v) {
      map.set(k, String(v));
    },
    removeItem(k) {
      map.delete(k);
    },
    dump() {
      return Object.fromEntries(map.entries());
    },
  };
}

function loadApp(summaryPayload, { initialStorage = {} } = {}) {
  const source = fs.readFileSync(APP_JS_PATH, "utf8");
  const ids = [
    "zone-pill",
    "egress-banner",
    "kpi-strip",
    "hour-card",
    "precision-pills",
    "filter-bar",
    "family-filter-bar",
    "filter-account",
    "filter-proxy",
    "filter-search",
    "btn-search-clear",
    "btn-hide-low",
    "btn-reset-filters",
    "expand-controls",
    "btn-expand-toggle",
    "filter-summary",
    "source-filter-bar",
    "matrix-region",
    "toast-root",
    "hour-model-sel",
    "hour-proxy-sel",
    "btn-export",
    "btn-prune",
    "btn-toggle-legacy",
    "btn-empty-reset",
  ];
  const elements = new Map(ids.map((id) => [id, createElement(id)]));
  const body = createElement("body");
  const storage = createMemoryStorage(initialStorage);
  const queried = [];

  const doc = {
    body,
    getElementById(id) {
      return elements.get(id) || null;
    },
    querySelectorAll() {
      return [];
    },
    createElement(tag) {
      return createElement(tag);
    },
  };

  const sandbox = {
    window: {
      persona: {
        theme: { dark: false, subscribe() {} },
        events: { subscribe() {} },
        data: {
          async query(name, params) {
            queried.push({ name, params });
            return summaryPayload;
          },
        },
        actions: {
          async invoke() {
            return {};
          },
        },
      },
    },
    document: doc,
    localStorage: storage,
    setTimeout() {},
    URL: { createObjectURL: () => "blob:test" },
    Blob: class {},
    console,
  };

  const ctx = vm.createContext(sandbox);
  vm.runInContext(
    `${source}
globalThis.__ttftTestExports = {
  state,
  render,
  renderKPIs,
  renderHourChart,
  renderFilterBar: typeof renderFilterBar === "function" ? renderFilterBar : null,
  renderMatrix,
  renderSourceBadges,
  classifyModelFamily: typeof classifyModelFamily === "function" ? classifyModelFamily : null,
  extractAccountOption: typeof extractAccountOption === "function" ? extractAccountOption : null,
  aggregateFamilyMetrics: typeof aggregateFamilyMetrics === "function" ? aggregateFamilyMetrics : null,
  recomputeVariantFromProxies: typeof recomputeVariantFromProxies === "function" ? recomputeVariantFromProxies : null,
  filterModels: typeof filterModels === "function" ? filterModels : null,
  groupModelsByFamily: typeof groupModelsByFamily === "function" ? groupModelsByFamily : null,
  extractFilterMetadata: typeof extractFilterMetadata === "function" ? extractFilterMetadata : null,
  toggleFamilyExpanded: typeof toggleFamilyExpanded === "function" ? toggleFamilyExpanded : null,
  setAllFamiliesExpanded: typeof setAllFamiliesExpanded === "function" ? setAllFamiliesExpanded : null,
  isFamilyExpanded: typeof isFamilyExpanded === "function" ? isFamilyExpanded : null,
  resetAllFilters: typeof resetAllFilters === "function" ? resetAllFilters : null,
  codexSourceSuffix: typeof codexSourceSuffix === "function" ? codexSourceSuffix : null,
  appendModelSuffix: typeof appendModelSuffix === "function" ? appendModelSuffix : null,
  formatModelDisplayName: typeof formatModelDisplayName === "function" ? formatModelDisplayName : null,
  formatModelWithSourceLabel: typeof formatModelWithSourceLabel === "function" ? formatModelWithSourceLabel : null,
  formatHourModelOptionLabel: typeof formatHourModelOptionLabel === "function" ? formatHourModelOptionLabel : null,
};`,
    ctx,
    { filename: APP_JS_PATH },
  );

  return {
    exports: ctx.__ttftTestExports,
    elements,
    storage,
    queried,
  };
}

const REPRESENTATIVE_SUMMARY = {
  range: "7d",
  zone: "Asia/Shanghai",
  sample_count: 10820,
  excluded_legacy_count: 410,
  median_tps: 120.3,
  coding_median_tps: 98.5,
  tps_sample_count: 3420,
  coding_tps_sample_count: 2270,
  tps_dominant_model: "deepseek-flash",
  tps_dominant_share_pct: 53,
  top_model_tps: [
    {
      model: "deepseek-flash",
      source_key: "hub_ai",
      source_label: "Hub AI",
      tps_count: 1810,
      tps_p50: 175.8,
      tps_p95: 371.5,
      share_pct: 53,
    },
    {
      model: "gpt-6.3-astra-high",
      source_key: "codex-company",
      source_label: "公司 Codex",
      tps_count: 910,
      tps_p50: 100.8,
      tps_p95: 182.3,
      share_pct: 27,
    },
  ],
  fastest_proxy: {
    proxy_node: "ZgoCloud-LA-ISP",
    p50_ms: 2360,
    count: 3387,
    vs_avg_pct: 18,
  },
  model_spread: {
    fastest_model: "deepseek-flash",
    fastest_source: "Hub AI",
    fastest_p50_ms: 709,
    fastest_count: 4531,
    slowest_model: "gemini-4-neon-xhigh",
    slowest_source: "AGY",
    slowest_p50_ms: 5950,
    slowest_count: 1196,
    ratio: 8.4,
    precision: "stream_ttft",
  },
  precision_counts: {
    stream_ttft: 8094,
    first_item: 2726,
  },
  by_hour: [
    { hour: 9, p50_ms: 1450, tps_p50: 112.0, count: 320 },
    { hour: 14, p50_ms: 2150, tps_p50: 96.4, count: 510 },
  ],
  by_model: [
    {
      model: "deepseek-flash",
      source_key: "hub_ai",
      source_label: "Hub AI",
      source_tone: "hub",
      source_detail: "launcher.deepseek",
      hub: true,
      precision: "stream_ttft",
      p50_ms: 709,
      p95_ms: 1790,
      tps_p50: 175.8,
      tps_p95: 371.5,
      tps_count: 1810,
      count: 4531,
      proxies: [
        {
          proxy_node: "直连 (DIRECT)",
          routing: "direct",
          active: true,
          egress_ip: "198.51.100.9",
          region: "CN · Tianjin",
          p50_ms: 709,
          p95_ms: 1790,
          tps_p50: 175.8,
          tps_p95: 371.5,
          count: 4531,
        },
      ],
    },
    {
      model: "gpt-6.3-astra-high",
      source_key: "codex-company",
      source_label: "公司 Codex",
      source_tone: "company",
      source_detail: "Team Plan 62",
      precision: "first_item",
      p50_ms: 6160,
      p95_ms: 17270,
      tps_p50: 100.8,
      tps_p95: 182.3,
      tps_count: 910,
      count: 2417,
      proxies: [
        {
          proxy_node: "公司内网直连 (DIRECT)",
          routing: "direct",
          region: "公司内网",
          p50_ms: 6160,
          p95_ms: 17270,
          tps_p50: 100.8,
          tps_p95: 182.3,
          count: 2417,
        },
      ],
    },
    {
      model: "gemini-4-neon-high",
      source_key: "agy",
      source_label: "AGY",
      source_tone: "agy",
      source_detail: "Google AI Ultra",
      precision: "stream_ttft",
      p50_ms: 5200,
      p95_ms: 12800,
      tps_p50: 224.4,
      tps_p95: 233.2,
      tps_count: 410,
      count: 1927,
      proxies: [
        {
          proxy_node: "ZgoCloud-LA-ISP",
          routing: "proxy",
          active: true,
          egress_ip: "203.0.113.122",
          region: "US · Los Angeles",
          p50_ms: 5200,
          p95_ms: 12800,
          tps_p50: 224.4,
          tps_p95: 233.2,
          count: 1927,
        },
      ],
    },
    {
      model: "gemini-4-neon-xhigh",
      source_key: "agy",
      source_label: "AGY",
      source_tone: "agy",
      source_detail: "Google AI Ultra",
      precision: "stream_ttft",
      p50_ms: 5950,
      p95_ms: 11660,
      tps_p50: 140.9,
      tps_p95: 188.3,
      tps_count: 220,
      count: 1196,
      proxies: [
        {
          proxy_node: "ZgoCloud-LA-ISP",
          routing: "proxy",
          active: true,
          egress_ip: "203.0.113.122",
          region: "US · Los Angeles",
          p50_ms: 5950,
          p95_ms: 11660,
          tps_p50: 140.9,
          tps_p95: 188.3,
          count: 1196,
        },
      ],
    },
    {
      model: "claude-opus-5-5-high",
      source_key: "claude",
      source_label: "Claude",
      source_tone: "claude",
      source_detail: "Claude Max",
      precision: "stream_ttft",
      p50_ms: 1820,
      p95_ms: 4100,
      tps_p50: 88.6,
      tps_p95: 115.2,
      tps_count: 165,
      count: 420,
      proxies: [
        {
          proxy_node: "Tokyo-BGP-01",
          routing: "proxy",
          egress_ip: "198.51.100.44",
          region: "JP · Tokyo",
          p50_ms: 1820,
          p95_ms: 4100,
          tps_p50: 88.6,
          tps_p95: 115.2,
          count: 420,
        },
      ],
    },
    {
      model: "gpt-6.3-astra",
      source_key: "codex",
      source_label: "个人 Codex",
      source_tone: "personal",
      source_detail: "Codex Plus",
      precision: "first_item",
      p50_ms: 2350,
      p95_ms: 5870,
      tps_p50: 52.4,
      tps_p95: 153.5,
      tps_count: 90,
      count: 160,
      proxies: [
        {
          proxy_node: "ZgoCloud-LA-ISP",
          routing: "proxy",
          egress_ip: "198.51.100.32",
          region: "CN · Los Angeles",
          egress_mismatch: true,
          egress_mismatch_note: "节点名标 US，实测出口为 CN · Los Angeles（历史缓存漂移或分流命中其他节点）",
          p50_ms: 2080,
          p95_ms: 2660,
          tps_p50: 52.4,
          tps_p95: 52.4,
          count: 6,
        },
        {
          proxy_node: "ZgoCloud-LA-ISP",
          routing: "proxy",
          active: true,
          egress_ip: "203.0.113.122",
          region: "US · Los Angeles",
          p50_ms: 2360,
          p95_ms: 5870,
          tps_p50: 52.3,
          tps_p95: 153.5,
          count: 154,
        },
      ],
    },
    {
      model: "gpt-6.3-astra-high",
      source_key: "codex",
      source_label: "个人 Codex",
      source_tone: "personal",
      source_detail: "Codex Plus",
      precision: "first_item",
      p50_ms: 2740,
      p95_ms: 10930,
      tps_p50: 51.1,
      tps_p95: 62.7,
      tps_count: 35,
      count: 71,
      proxies: [
        {
          proxy_node: "ZgoCloud-LA-ISP",
          routing: "proxy",
          active: true,
          egress_ip: "203.0.113.122",
          region: "US · Los Angeles",
          p50_ms: 2740,
          p95_ms: 10930,
          tps_p50: 51.1,
          tps_p95: 62.7,
          count: 71,
        },
      ],
    },
    {
      model: "gpt-6.3-astra-default",
      source_key: "codex",
      source_label: "个人 Codex",
      source_tone: "personal",
      source_detail: "Codex Plus",
      precision: "first_item",
      p50_ms: 2400,
      p95_ms: 3650,
      tps_p50: 50.9,
      tps_p95: 54.2,
      tps_count: 18,
      count: 40,
      proxies: [
        {
          proxy_node: "ZgoCloud-LA-ISP",
          routing: "proxy",
          active: true,
          egress_ip: "203.0.113.122",
          region: "US · Los Angeles",
          p50_ms: 2340,
          p95_ms: 3660,
          tps_p50: 50.9,
          tps_p95: 54.2,
          count: 39,
        },
        {
          proxy_node: "未知代理",
          routing: "proxy",
          p50_ms: 2940,
          p95_ms: 2940,
          tps_p50: 0,
          tps_p95: 0,
          count: 1,
        },
      ],
    },
    {
      model: "gpt-6.3-astra",
      source_key: "codex-company",
      source_label: "公司 Codex",
      source_tone: "company",
      source_detail: "Team Plan 62",
      precision: "first_item",
      p50_ms: 4760,
      p95_ms: 11870,
      tps_p50: 99.6,
      tps_p95: 116.8,
      tps_count: 15,
      count: 27,
      proxies: [
        {
          proxy_node: "公司内网直连 (DIRECT)",
          routing: "direct",
          region: "公司内网",
          p50_ms: 4760,
          p95_ms: 11870,
          tps_p50: 99.6,
          tps_p95: 116.8,
          count: 27,
        },
      ],
    },
    {
      model: "qwen-3-coder",
      source_key: "hub_ai",
      source_label: "Hub AI",
      source_tone: "hub",
      source_detail: "launcher.qwen",
      hub: true,
      precision: "stream_ttft",
      p50_ms: 820,
      p95_ms: 1540,
      tps_p50: 132.0,
      tps_p95: 180.0,
      tps_count: 24,
      count: 30,
      proxies: [
        {
          proxy_node: "直连 (DIRECT)",
          routing: "direct",
          egress_ip: "198.51.100.9",
          region: "CN · Tianjin",
          p50_ms: 820,
          p95_ms: 1540,
          tps_p50: 132.0,
          tps_p95: 180.0,
          count: 30,
        },
      ],
    },
    {
      model: "gpt-6.3-astra-low",
      source_key: "codex-company",
      source_label: "公司 Codex",
      source_tone: "company",
      source_detail: "Team Plan 62",
      precision: "first_item",
      p50_ms: 3750,
      p95_ms: 3750,
      tps_p50: 0,
      tps_p95: 0,
      tps_count: 0,
      count: 1,
      proxies: [
        {
          proxy_node: "公司内网直连 (DIRECT)",
          routing: "direct",
          region: "公司内网",
          p50_ms: 3750,
          p95_ms: 3750,
          tps_p50: 0,
          tps_p95: 0,
          count: 1,
        },
      ],
    },
  ],
  by_proxy: [
    {
      proxy_node: "ZgoCloud-LA-ISP",
      routing: "proxy",
      active: true,
      egress_ip: "203.0.113.122",
      region: "US · Los Angeles",
      p50_ms: 4820,
      p95_ms: 12100,
      tps_p50: 170.2,
      tps_p95: 220.5,
      tps_count: 773,
      count: 3393,
      models: [
        {
          model: "gemini-4-neon-high",
          source_key: "agy",
          source_label: "AGY",
          source_tone: "agy",
          source_detail: "Google AI Ultra",
          precision: "stream_ttft",
          p50_ms: 5200,
          p95_ms: 12800,
          tps_p50: 224.4,
          tps_p95: 233.2,
          tps_count: 410,
          count: 1927,
        },
        {
          model: "gpt-6.3-astra",
          source_key: "codex",
          source_label: "个人 Codex",
          source_tone: "personal",
          source_detail: "Codex Plus",
          precision: "first_item",
          p50_ms: 2350,
          p95_ms: 5870,
          tps_p50: 52.4,
          tps_p95: 153.5,
          tps_count: 90,
          count: 160,
        },
      ],
    },
  ],
};

test("classifyModelFamily automatically routes GPT/o-series/codex, Gemini, Claude, DeepSeek, and Other", async () => {
  const { exports } = loadApp(REPRESENTATIVE_SUMMARY);
  assert.equal(typeof exports.classifyModelFamily, "function");

  const cases = [
    ["gpt-6.3-astra-high", "gpt", "GPT"],
    ["gpt-4o-mini", "gpt", "GPT"],
    ["o1-preview", "gpt", "GPT"],
    ["o1", "gpt", "GPT"],
    ["o3-mini", "gpt", "GPT"],
    ["o4-mini-high", "gpt", "GPT"],
    ["codex", "gpt", "GPT"],
    ["codex-mini-latest", "gpt", "GPT"],
    ["codex (历史未捕获具体模型)", "gpt", "GPT"],
    ["openai/gpt-5.2", "gpt", "GPT"],
    ["team-plan:62:gpt-6.3-astra", "gpt", "GPT"],
    ["gemini-4-neon-high", "gemini", "Gemini"],
    ["gemini-2.5-pro", "gemini", "Gemini"],
    ["google/gemini-3-flash", "gemini", "Gemini"],
    ["claude-opus-5-5-high", "claude", "Claude"],
    ["anthropic/claude-sonnet-4", "claude", "Claude"],
    ["deepseek-flash", "deepseek", "DeepSeek"],
    ["deepseek-v4-1-flash-economy", "deepseek", "DeepSeek"],
    ["qwen-3-coder", "other", "其他"],
    ["llama-4-maverick", "other", "其他"],
    ["", "other", "其他"],
  ];

  for (const [modelName, expectedId, expectedLabel] of cases) {
    const fam = exports.classifyModelFamily({ model: modelName });
    assert.equal(fam.id, expectedId, `model=${modelName}`);
    assert.equal(fam.label, expectedLabel, `model=${modelName}`);
  }
});

test("groupModelsByFamily sorts families and intra-family variants by sample count descending with weighted metrics", async () => {
  const { exports } = loadApp(REPRESENTATIVE_SUMMARY);
  const groups = exports.groupModelsByFamily(REPRESENTATIVE_SUMMARY.by_model);

  assert.deepEqual(
    Array.from(groups, (g) => g.id),
    ["deepseek", "gemini", "gpt", "claude", "other"],
  );

  const gpt = groups.find((g) => g.id === "gpt");
  assert.equal(gpt.label, "GPT");
  assert.equal(gpt.variant_count, 6);
  assert.equal(gpt.count, 2417 + 160 + 71 + 40 + 27 + 1);
  assert.equal(gpt.has_egress_mismatch, true);
  assert.deepEqual(
    Array.from(gpt.variants, (v) => v.count),
    [2417, 160, 71, 40, 27, 1],
  );
  // Weighted P50 TTFT for GPT:
  const expectedGptP50 = Math.round(
    (6160 * 2417 + 2350 * 160 + 2740 * 71 + 2400 * 40 + 4760 * 27 + 3750 * 1) / 2716,
  );
  assert.equal(gpt.ttft_p50_ms, expectedGptP50);
  assert.ok(gpt.ttft_p95_ms >= gpt.ttft_p50_ms);
  assert.ok(Number.isFinite(gpt.tps_p50) && gpt.tps_p50 > 80);

  // Edge case: missing/NaN/zero metrics never produce NaN.
  const emptyAgg = exports.aggregateFamilyMetrics([]);
  assert.equal(emptyAgg.count, 0);
  assert.equal(emptyAgg.ttft_p50_ms, 0);
  assert.equal(emptyAgg.ttft_p95_ms, 0);
  assert.equal(emptyAgg.tps_p50, 0);

  const noTpsAgg = exports.aggregateFamilyMetrics([
    { count: 1, p50_ms: 3750, p95_ms: 3750, tps_p50: NaN, tps_count: 0, proxies: [] },
  ]);
  assert.equal(noTpsAgg.ttft_p50_ms, 3750);
  assert.equal(noTpsAgg.tps_p50, 0);
  assert.equal(noTpsAgg.tps_count, 0);
});

test("combined filters update family aggregates, proxy subsets, low-sample toggle, and empty state accurately", async () => {
  const { exports, elements } = loadApp(REPRESENTATIVE_SUMMARY);
  await new Promise((r) => setImmediate(r));

  // 1. Hide low-sample (<5) drops gpt-6.3-astra-low (count=1) from GPT (6 -> 5 models, 2716 -> 2715 samples).
  const lowFiltered = exports.filterModels(REPRESENTATIVE_SUMMARY.by_model, {
    familyFilter: "gpt",
    hideLowSample: true,
  });
  assert.equal(lowFiltered.hiddenLowSampleCount, 1);
  assert.equal(lowFiltered.variants.length, 5);
  const gptOnly = exports.groupModelsByFamily(lowFiltered.variants)[0];
  assert.equal(gptOnly.variant_count, 5);
  assert.equal(gptOnly.count, 2715);

  // 2. Account filter dynamically matches "Codex Plus" and "Google AI Ultra".
  const codexPlus = exports.filterModels(REPRESENTATIVE_SUMMARY.by_model, {
    accountFilter: "Codex Plus",
  });
  assert.equal(codexPlus.variants.length, 3);
  assert.equal(
    codexPlus.variants.reduce((acc, v) => acc + v.count, 0),
    160 + 71 + 40,
  );

  const googleUltra = exports.filterModels(REPRESENTATIVE_SUMMARY.by_model, {
    accountFilter: "Google AI Ultra",
  });
  assert.equal(googleUltra.variants.length, 2);
  assert.equal(googleUltra.variants[0].model, "gemini-4-neon-high");

  // 3. Proxy filter narrows per-model proxy rows AND recalculates variant sample count & latency!
  const unknownProxy = exports.filterModels(REPRESENTATIVE_SUMMARY.by_model, {
    proxyFilter: "未知代理",
  });
  assert.equal(unknownProxy.variants.length, 1);
  assert.equal(unknownProxy.variants[0].model, "gpt-6.3-astra-default");
  assert.equal(unknownProxy.variants[0].count, 1);
  assert.equal(unknownProxy.variants[0].p50_ms, 2940);
  assert.equal(unknownProxy.variants[0].proxies.length, 1);

  // 4. Proxy filter + hideLowSample yields empty result and renders resettable empty state.
  exports.state.proxyFilter = "未知代理";
  exports.state.hideLowSample = true;
  exports.render();
  const emptyHtml = elements.get("matrix-region").innerHTML;
  assert.match(emptyHtml, /当前筛选条件下暂无匹配的模型数据/);
  assert.match(emptyHtml, /btn-empty-reset/);
  assert.doesNotMatch(emptyHtml, /NaN/);

  // 5. Reset restores full list cleanly.
  exports.resetAllFilters();
  exports.render();
  const restoredHtml = elements.get("matrix-region").innerHTML;
  assert.match(restoredHtml, /data-family-id="gpt"/);
  assert.match(restoredHtml, /6 个模型/);
  assert.match(restoredHtml, /2716 次/);

  // 6. Keyword search matches proxy region/node and narrows accurately.
  const tokyoSearch = exports.filterModels(REPRESENTATIVE_SUMMARY.by_model, {
    searchQuery: "tokyo",
  });
  assert.equal(tokyoSearch.variants.length, 1);
  assert.equal(tokyoSearch.variants[0].model, "claude-opus-5-5-high");
});

test("default collapsed state, family expand/collapse toggle, persistence, and variant details", async () => {
  const { exports, elements, storage } = loadApp(REPRESENTATIVE_SUMMARY);
  await new Promise((r) => setImmediate(r));

  // Default state: all families collapsed so one screen shows every family cleanly.
  const collapsedHtml = elements.get("matrix-region").innerHTML;
  assert.match(collapsedHtml, /data-family-id="deepseek"/);
  assert.match(collapsedHtml, /data-family-id="gemini"/);
  assert.match(collapsedHtml, /data-family-id="gpt"/);
  assert.match(collapsedHtml, /data-family-id="claude"/);
  assert.match(collapsedHtml, /data-family-id="other"/);
  assert.doesNotMatch(collapsedHtml, /class="matrix-card variant-card"/);
  assert.equal(elements.get("btn-expand-toggle").textContent, "全部展开");

  // Family filter bar lists only present families with counts.
  const famBarHtml = elements.get("family-filter-bar").innerHTML;
  assert.match(famBarHtml, /data-family=""[^>]*>.*全部.*10820/);
  assert.match(famBarHtml, /data-family="gpt"[^>]*>.*GPT.*2716/);
  assert.match(famBarHtml, /data-family="gemini"[^>]*>.*Gemini.*3123/);

  // Dynamic account and proxy dropdowns include expected options.
  const accSelHtml = elements.get("filter-account").innerHTML;
  assert.match(accSelHtml, /Codex Plus \(271\)/);
  assert.match(accSelHtml, /Team Plan 62 \(2445\)/);
  assert.match(accSelHtml, /Google AI Ultra \(3123\)/);
  assert.match(accSelHtml, /Claude Max \(420\)/);
  const proxySelHtml = elements.get("filter-proxy").innerHTML;
  assert.match(proxySelHtml, /ZgoCloud-LA-ISP/);
  assert.match(proxySelHtml, /Tokyo-BGP-01/);

  // Expand GPT family: renders all 6 variants with Codex Plus, Team Plan 62, first_item, and egress mismatch warning.
  exports.toggleFamilyExpanded("gpt");
  exports.render();
  const expandedGptHtml = elements.get("matrix-region").innerHTML;
  assert.match(expandedGptHtml, /aria-expanded="true"[^>]*aria-controls="family-body-gpt"/);
  assert.match(expandedGptHtml, /gpt-6\.3-astra-high-company/);
  assert.match(expandedGptHtml, /gpt-6\.3-astra-personal/);
  assert.match(expandedGptHtml, /Codex Plus/);
  assert.match(expandedGptHtml, /Team Plan 62/);
  assert.match(expandedGptHtml, /first_item/);
  assert.match(expandedGptHtml, /⚠ 出口地区不符/);
  // Gemini stays collapsed while GPT is expanded.
  assert.doesNotMatch(expandedGptHtml, /gemini-4-neon-xhigh/);

  // Persistence: reload with saved storage keeps GPT expanded.
  const persisted = storage.dump();
  const reloaded = loadApp(REPRESENTATIVE_SUMMARY, { initialStorage: persisted });
  await new Promise((r) => setImmediate(r));
  assert.equal(reloaded.exports.isFamilyExpanded("gpt"), true);
  assert.equal(reloaded.exports.isFamilyExpanded("gemini"), false);

  // Expand all / collapse all toggle works across all visible families.
  exports.setAllFamiliesExpanded(["deepseek", "gemini", "gpt", "claude", "other"], true);
  exports.render();
  assert.equal(elements.get("btn-expand-toggle").textContent, "全部收起");
  assert.match(elements.get("matrix-region").innerHTML, /gemini-4-neon-xhigh/);
  assert.match(elements.get("matrix-region").innerHTML, /claude-opus-5-5-high/);

  exports.setAllFamiliesExpanded(["deepseek", "gemini", "gpt", "claude", "other"], false);
  exports.render();
  assert.equal(elements.get("btn-expand-toggle").textContent, "全部展开");
  assert.doesNotMatch(elements.get("matrix-region").innerHTML, /class="matrix-card variant-card"/);
});

test("by_proxy view also respects family, account, and low-sample filters", async () => {
  const { exports, elements } = loadApp(REPRESENTATIVE_SUMMARY);
  await new Promise((r) => setImmediate(r));

  exports.state.view = "proxy";
  exports.state.familyFilter = "gpt";
  exports.render();

  const proxyHtml = elements.get("matrix-region").innerHTML;
  assert.match(proxyHtml, /ZgoCloud-LA-ISP/);
  assert.match(proxyHtml, /gpt-6\.3-astra-personal/);
  assert.doesNotMatch(proxyHtml, /gemini-4-neon-high/);
  assert.match(proxyHtml, /160 次/);
  assert.equal(elements.get("expand-controls").classList.contains("hidden"), true);
});
