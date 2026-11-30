# Pro 单进程多会话灰度

灰度单位是一台机器上的一个 Pro CLI 目录。在该目录放置 `.persona-pro-slots.json` 后，新启动的 companion 启用灰度。空对象使用 10 槽，`{"slots":2}` 使用 2 槽，允许 0–10 的整数。启用前应排空既有 Pro 进程并使 companion、herdr 和额度 reporter 三份代码同时就绪。任一组件的旧版本或绕开这些入口的手工 CLI 都不受新锁约束。本次仅交付源码。

`agy`、`agy-pro` 及映射到相同 HOME 的托管名称共用槽和一个显式设置 `--process-per-session=false` 的 ACP。POSIX 启动器依赖 Python 3 的 flock，凭据进程持有实际目录内的 `.persona-agy.lock`，退出即释放。默认未登记的机器沿用基线。登记后容量每次准入重读，0 排空新请求；删除配置但保留账本时退到 1 槽。请保留锁文件的 inode。

- 空会话创建时临时占槽，有 prompt 的启动持续占到该轮结束，等待审批期间仍占槽。同会话后续输入按次序获取模型、设置选项、执行。中断和审批直接送往原会话。
- `agy_profile_busy` 表示尚未向 ACP 投递。受监督的任务进入 Hub 同一 to-do 队列，沿用原请求键，在原机器的 Pro 上重试。普通 RPC 直接返回容量与占用。队列沿用 Hub 的 90 秒间隔、10 次或 30 分钟上限。
- 额度 reporter 在灰度目录读取已有额度样本与 companion 快照。快照中的 PID 需要匹配在运行的 ACP 才计入活跃数。等待首次会话返回目录时，型号列表可以为空。独立启动的手工 agy 不会主动取得 companion 锁。
- herdr 原生终端依赖活的 foreground PID、stdio 和本地审批观察器。现有接口无法把 companion 的 ACP session ID 接入该终端。灰度 Pro 的无人值守启动、直接 profile runner 及恢复入口给出可读拒绝；从 Persona 选择 agy-pro 可继续派活。已有终端可继续观察。

## 断线核查

ACP 断线即撤销旧卡片，按原 UUID、cwd 和 MCP 配置加载会话，失败时逐个退避。投递前 SQLite 已记录本轮可能执行。原执行进程的代次、请求键、工具调用 ID 和最后收到的状态留在账本中。工具通知可能漏报，单条 prompt 可以触发多种副作用。待核查的轮次只冻结原会话的输入，其他 Pro 会话仍按槽位启动。原请求键和操作记录保留在账本中。

接替的 ACP 完成初始化、取得同一目录的内核锁后，companion 才能核实旧代次已失去所有权。原生状态分为运行、终止和未知。摘要缺失、没有对应 UUID、状态未知时，原轮次保留为 inflight。卡片收到本人点击后重新读取原生状态，以导出的显式输入、终态步骤和摘要步数核对同一轮次。新轮次在投递前同时保存输入摘要、下一步骤位置和开始时间。旧账本可以用导出输入中的请求键匹配，缺少关联证据时需要走下方人工核查命令。对可以核查的轮次，原 Agent 卡显示提问。历史裸 ID 的卡沿用原 Agent 地址，需要本机物理归属唯一。请先确认原作业及其子作业均已终止，并核对文件和外部回执。代答、过期答复或核查时读库失败后，必须重新点选。

| 卡片选项 | 账本结果 |
| --- | --- |
| 已核对，未执行 | 将该轮标记为 `settled`，记录 `not_executed`。需要执行时可主动发起新请求。 |
| 已执行 | 将该轮标记为 `settled`，记录 `executed`。原请求键继续去重。 |

两个选项都只写账本，原命令重放次数为 0。取消或归档会话时，companion 撤销该会话排队的输入，等当前 prompt 的终态回执到达后才确认结算。取消通知之后若连接又中断，原轮次保留待核查。共享 Pro 归档等待 owner 回执；待核查时保留原卡，恢复归档后才能再次提交输入。其他会话可以继续工作。

在隔离测试或未来维护窗，用只读 SQLite 查询现场。以下的 `$store` 是本次灰度的实际 Pro CLI 目录。未答复的启动也应先用权威会话清单核对原 ID、cwd 和开始时间。

```sh
sqlite3 -readonly "$store/.persona-pro-sessions.sqlite" \
  "SELECT s.raw,s.address,s.cwd,t.request,t.generation,t.created FROM turns t JOIN sessions s ON s.raw=t.raw WHERE t.state='inflight';"
sqlite3 -readonly "$store/.persona-pro-sessions.sqlite" "SELECT * FROM operations;"
sqlite3 -readonly "$store/.persona-pro-sessions.sqlite" "SELECT * FROM starts WHERE ready=0;"
```

| 逐项核对结果 | 操作 |
| --- | --- |
| 已证明未投递，原执行者已退出，前置条件仍匹配，文件与下游均确认无副作用 | 记录 undelivered。对缺少响应的启动还要求核对会话清单，再允许原启动键投递一次。已绑定 UUID 的启动复用该 UUID。 |
| PID 加启动时间吻合、旧作业仍运行，或服务回执显示处理中 | wait。监视原作业直到终态，保持冻结。 |
| 原作业已终止，目标文件及全部外部副作用均与唯一作业号或回执匹配 | completed。补记完成并跳过已执行命令。 |
| 全部目标与回执明确缺失，执行者已终止，所有副作用已查，前置状态一致 | missing。只允许人工发出针对缺失步骤的新指令，使用原业务幂等键。 |
| 部分写入、目标有其他修改、回执不可查、证据矛盾 | review。保留原文件、输出和回执，交负责人核对。 |

维护人员用原作业号和 PID 启动时间查运行/退出状态，比较限定文件的原始版本、预期内容和全部写入目标，按业务键向下游查询接单及最终回执。须覆盖整轮及所有可能的副作用。将来源写成 evidence.json 的引用；以下为示例，仅用于一轮匹配完成的情况。

```json
{
  "raw": "<原生 UUID>",
  "request": "<原请求键>",
  "generation": "<账本中的代次>",
  "old_job": "terminated",
  "files": "matched",
  "receipt": "matched",
  "all_effects_checked": true,
  "conflict": false,
  "references": ["job-42 PID/启动与退出记录", "预期文件摘要及唯一完成标记", "下游请求的完整回执"]
}
```

写回前排空并停止测试/待维护的 Pro owner。源码树中的判定工具取得同一内核锁，验证账本主键和代次，写回证据文件路径及 SHA-256。工具依据负责人已核实的事实判定，不执行命令或投递 prompt。证据不确定时使用 unknown。证明没有投递时另填 `"delivery":"never_sent"`、`"preconditions_match":true`，启动核查还要填 `"inventory_checked":true`。无原始 UUID 的启动使用短横线占位。无任何文件或外部效果的步骤，应先证明对应效果集合为空，再按已查的结果填写。

```sh
python3 integrations/antigravity/operations/reconcile.py "$store" "$raw" "$request" "$generation" evidence.json
```

### 确认全部未结算

在同一维护窗，把已核查的各轮证据对象放入一个 JSON 数组。每个对象采用上面的证据格式，分别填写原生 UUID、请求键和代次，再显式运行：

```sh
python3 integrations/antigravity/operations/reconcile.py --confirm-all "$store" verified-turns.json
```

命令取得独占锁，在单一事务内扫描所有 inflight turn，输出 `settled` 和 `retained` 数量。执行者仍持锁时整次操作拒绝写入。作业仍在运行、证据缺失或代次不匹配的轮次留在账本中。同一事务用原生 UUID 和请求键查询 operations。若清单声明 never_sent 而本机已有工具通知，输出 conflicts（含请求、代次和原因），保留该行。重复执行同一清单只处理仍未结算的匹配轮次。未绑定 turn 的启动请求继续走单项启动核查。

## 回滚

把该 Pro 目录的 slots 改为 0，等待在途轮次和作业结束；任何断线轮次先按上表结算。再改为 1 并用两个测试任务核验“一项运行，另一项排队”。代码回退前先隔离所有尚未核实的 to-do，防止旧版 Hub 重发，并保留账本、核查材料和旁路封禁。三仓的回退 commit 见本单验收报告。保护期配置及线上组 cap 均无需改动。
