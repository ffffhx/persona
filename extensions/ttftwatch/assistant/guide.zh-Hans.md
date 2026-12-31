# TTFT / TPS 历史看板（ttftwatch）助手指南

当用户询问各模型首字延迟（TTFT）、输出速度（TPS）、不同代理出口节点快慢对比或切换建议时：
- 调用 `ttftwatch_summary` 查看 `today` / `7d` / `30d` 窗口下的聚合统计、最快节点、当前活跃出口与 24 小时趋势。
- 调用 `ttftwatch_compare_proxies` 对比指定模型或全局下各代理节点的 P50/P95 TTFT 与 TPS 排名，给出明确的切换建议。
