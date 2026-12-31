# TTFT / TPS Dashboard (`ttftwatch`)

Standalone Persona extension that passively observes and aggregates model × proxy egress node first-token latency (TTFT) and streaming generation throughput (TPS) with P50/P95 percentiles, fastest egress node comparison, and 24-hour distribution.

## Dashboard Features (`web/privileged/dashboard/`)

- **Collapsible Model-Family Grouping**: Automatically groups models by family (`GPT` for `gpt-*`/`o1*`/`o3*`/`o4*`/`codex*`, `Gemini` for `gemini-*`, `Claude` for `claude-*`, `DeepSeek` for `deepseek-*`, and `其他` for everything else), sorted by total sample count descending both across families and across variants within each family.
- **Per-Family Aggregate Summary Header**: Defaults to a compact collapsed list showing family name, variant count, total samples, weighted TTFT P50/P95, TPS P50, and egress-mismatch indicator. Clicking any header expands its child variant cards with full per-proxy metrics, account labels, precision tags, and egress warnings. Includes an **Expand All / Collapse All** toggle with `localStorage` persistence.
- **Top Filter Bar**:
  - Dynamic family quick-filter capsules (only showing families present in the dataset, with sample counts).
  - Account / source selector (e.g., `Codex Plus`, `Team Plan 62`, `Google AI Ultra`, `Hub AI`), proxy egress node selector, multi-token keyword search, **Hide low-sample (<5)** toggle, and one-click **Reset**.
  - All family aggregates, variant metrics, and empty states update live with zero `NaN` values.

## Verification

```sh
# Sync or check web_bundle SHA-256 digests in persona-extension.json
node extensions/ttftwatch/scripts/sync-manifest.mjs --check

# Run dashboard unit tests
node --test extensions/ttftwatch/tests/dashboard.test.mjs
```

## Notes on Prebuilt Binaries

Per repository layout policy (`scripts/extensions/check-layout.py`), compiled binaries are never committed under `extensions/`. When assembling a local release archive from an existing installation, combine the platform binaries under `bin/` with the manifest, assistant guides, and `web/privileged/dashboard/` assets from this directory after verifying `sync-manifest.mjs --check`.
