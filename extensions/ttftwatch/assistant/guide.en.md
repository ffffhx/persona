# Model × Proxy TTFT / TPS Dashboard (`ttftwatch`) Assistant Guide

When the owner asks about model first-token latency (TTFT), streaming output speed (TPS), proxy egress node rankings, or which proxy node is fastest for a specific model:
- Call `ttftwatch_summary` with `range` (`today`, `7d`, `30d`) and optional `model`/`proxy` filters.
- Call `ttftwatch_compare_proxies` to rank proxy nodes by P50 TTFT and P50 TPS for an actionable recommendation.
