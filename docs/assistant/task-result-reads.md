# Web 侧边栏的结果已读回执

桌面 Web 和手机 Web 抽屉使用同一个四入口投影。每份可读结果有一个独立 UUID。manager 的 PostgreSQL 数据库对应单所有者域，表内以任务 ID 和结果 UUID 确认归属。工作轮次取任务创建或最近重开时间。Agent 来源另存机器、会话和答复项 ID。重放同一来源沿用原 UUID。新轮只替换同一会话的旧答复，其他会话的成果继续保留。旧轮回执仍可确认自己的 UUID。

## 协议

- manager 的任务列表新增可选的 `task_results`。每项返回 `id`、`text`、可选的 `machine_id/session_id/item_id`、`seen` 和 `legacy`。ask.done 对应的结果带原始 `ask_round`，Web 以精确轮次绑定当前显示的结论。没有正文的历史关闭保留为空并标记 legacy，无法创建回执。空列表表示本次查到零份，缺字段表示该 manager 未提供持久读态。
- 聚合任务列表的 `complete_managers` 标明哪些 manager 提供了完整列表。缺少完整性声明的空页和部分列表保留已有行，只有权威完整列表的缺项或明确删除会移除行。
- 新 Web 仅在结果自身进入前台可见区域或用户明确点选该份结果时，发起 `PUT /api/v1/todos/{todo}/results/{result}/seen`，按原任务 manager 路由。成功响应为 `{"result_id":"<UUID>"}`。重复提交幂等，其他任务的 UUID 返回 404，非 full 角色返回 403，持久存储不可用返回 503。
- 客户端在本地保存按登录域、manager、任务和结果区分的待发项。收到匹配的确认或从服务器读到该 UUID 的回执才显示已读。旧客户端可继续使用任务级 seen 接口。

## 迁移

随 manager 的常规数据库迁移，在每个 manager 数据库事务内执行 `20261128080000_task_result_reads.sql`。它建立 `task_results` 和 `task_result_reads`，为关闭、交付记录及完成回执安装触发器。关注事项按 `todo_decisions.id` 逐份回填正式报告，并在插入新报告的事务中发布结果。已有可定位的完成事件回填为历史结果。孤立的旧答复有交付证据时按 R08 展示。旧 `seen_at` 保留原值，回执表初始为空。缺乏逐份证据的历史交付进入 R08，显示「历史已读无法核实」。打开可定位的旧结果后可以取得该份的首次确认。升级时先使 manager 和 hub 支持新协议，再更新 Web。没有持久库的旧 manager 只能提供兼容展示。

## 回滚

应用回退可保留新增表及触发器，以便恢复新版本后继续使用已写入的 UUID 和回执。需要完全恢复旧库结构时，先隔离新版本写入，备份两张新表，再对每个 manager 数据库执行下列事务。回滚后旧客户端仍使用原 `todos.seen_at`。如再次升级，应从一致的备份恢复两表及迁移记录，否则历史回执无法重建。

```sql
BEGIN;
DROP TRIGGER task_result_on_report ON todo_decisions;
DROP FUNCTION task_result_report();
DROP TRIGGER task_result_on_feed ON assistant_feed;
DROP TRIGGER task_result_on_setting ON settings;
DROP TRIGGER task_result_on_close ON todos;
DROP FUNCTION task_result_feed(), task_result_setting_trigger(),
              task_result_setting(text,jsonb,jsonb,boolean), task_result_close();
DROP TABLE task_result_reads, task_results;
DELETE FROM schema_migrations
WHERE part = 'manager' AND version = 20261128080000;
COMMIT;
```

此分支直接从 ec472c57 升级。上一轮评审稿未部署。曾在私有测试库安装评审稿的，可在该测试库使用上一稿的完整回滚 SQL 后重新迁移。
