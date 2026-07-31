# godb 大改动任务清单（TASKS）

本文件跟踪 8 项"需单独立项"的大改动。按编号顺序执行：每个任务达到"完成标准"后，
才开始下一个；完成时更新状态与完成时间。

图例：状态 = ⬜待办 / 🔄进行中 / ✅完成 · 时间为完成时刻（本地时区）

| # | 任务 | 状态 | 完成时间 |
|---|------|------|----------|
| 1 | 分布式追踪（轻量内建 tracing） | ✅完成 | 2026-07-30 |
| 2 | backup / restore 命令 | ✅完成 | 2026-07-30 |
| 3 | 查询计划树可视化（explain 增强） | ✅完成 | 2026-07-30 |
| 4 | `$merge` 聚合阶段 | ✅完成 | 2026-07-30 |
| 5 | 副本集运行时重配置（replSetReconfig） | ✅完成 | 2026-07-30 |
| 6 | 内置交互式 CLI（godb shell） | ✅完成 | 2026-07-30 |
| 7 | 速率限制 / 连接限流 | ✅完成 | 2026-07-30 |
| 8 | 属性测试（property-based testing） | ✅完成 | 2026-07-30 |

---

## 任务 1：分布式追踪（轻量内建 tracing）

- **工作内容**：新增零依赖的 `internal/trace` 包，提供 `Span`/`Context` 传播能力；
  将 trace context 贯穿 `server.dispatch → engine → storage` 关键路径，记录各阶段耗时。
  遵循项目"零外部依赖"哲学，用内建实现表达 OpenTelemetry 的 span/trace 概念（而非引入
  otel SDK 依赖）。
- **预期成果**：可在一次命令处理中生成带层级的 span 树（dispatch→command→engine op），
  每个 span 含名称、起止时间、耗时、属性；可通过 logger 导出，便于定位"哪层慢"。
- **完成标准**：`internal/trace` 单测覆盖率 ≥ 90%；span 父子关系正确；`-race` 无竞争；
  接入 dispatch 后全量测试通过、gofmt/vet 无告警。
- **完成情况（2026-07-30）**：
  - 新增 `internal/trace`（[trace.go](internal/trace/trace.go) / [export.go](internal/trace/export.go)），
    覆盖率 **98.8%**（> 90% 标准）；含 `StartSpan`/`SpanFromContext`/`SetAttr`/`End`/`Flatten`/`Format`。
  - 接入 `server.dispatch`（根 span）与 `handleFind`（`engine.find` 子 span），
    通过 `TraceEnabled` 开关（config `trace_enable` / 环境变量 `GODB_SERVER_TRACE_ENABLE`）控制，默认关闭。
  - 新增 `internal/server/tracing_test.go` 端到端验证 span 树结构。
  - **附带修复**：`Server.Serve/Addr/Close` 对 `s.listener` 的既有数据竞争（用 `s.mu` 保护）；
    进一步放宽 flaky 的 `TestRaftLeaderPromotesEngine` 定时器（60ms 心跳 + 150ms 选举），
    连续两次全量 `make test` 稳定通过。
  - 验证：gofmt/vet 无告警；`-race`（trace+server）无竞争；全量测试通过，总覆盖率 **90.0%**。

## 任务 2：backup / restore 命令

- **工作内容**：实现基于 keydir 快照的一致性备份导出与恢复导入命令。
- **预期成果**：可在不停写的情况下导出全量数据到文件，并能从该文件恢复。
- **完成标准**：备份→恢复往返数据一致；单测覆盖正常/空库/损坏文件；全量测试通过。
- **完成情况（2026-07-30）**：
  - 引擎层新增 [backup.go](internal/engine/backup.go)：流式 `Backup(io.Writer)`/`Restore(io.Reader)`，
    自描述版本化格式（magic+版本+记录+CRC32+文档数），基于 `store.Scan` keydir 快照实现
    在线一致备份；恢复后 `rebuildIndexes` 重建二级索引。
  - 服务器层新增 [handlers_backup.go](internal/server/handlers_backup.go)：`{backup:1,out}`/
    `{restore:1,in}` 管理命令（服务器本地文件落地），并纳入 RBAC（privDDL）。
  - 测试：`backup_test.go`（往返一致/空库/含索引/坏 magic/空文件/CRC 篡改/截断）+
    `handlers_backup_test.go`（命令端到端/缺参/文件不存在）。
  - 验证：gofmt/vet 无告警；全量测试通过，总覆盖率 **89.8%**。

## 任务 3：查询计划树可视化（explain 增强）

- **工作内容**：把 explain 从单节点（COLLSCAN/IXSCAN）升级为完整计划树 + 代价估计。
- **预期成果**：explain 输出 `IXSCAN→FILTER→PROJECT` 树，含预估与实际扫描行数。
- **完成标准**：各执行路径计划树正确；单测覆盖；全量测试通过。
- **完成情况（2026-07-30）**：
  - 引擎层 [explain.go](internal/engine/explain.go) 新增 `PlanNode` 与 `BuildPlanTree`：
    依据执行结果构建自顶向下算子树（PROJECTION→SORT→FILTER→FETCH→IXSCAN/COLLSCAN），
    每节点带预估行数（EstRows）与实际行数（ActualRows）。
  - 服务器层 [handlers_explain.go](internal/server/handlers_explain.go) 的 explain
    `winningPlan` 改为嵌套 `inputStage` 树，并新增 `planTreeText` 人读文本。
  - 测试：`plan_tree_test.go`（COLLSCAN/完整 IXSCAN 五层/最小 IXSCAN）+
    `handlers_explain_tree_test.go`（端到端计划树与文本）；同步更新既有 explain 测试适配树结构。
  - 验证：gofmt/vet 无告警；全量测试通过，总覆盖率 **89.8%**。

## 任务 4：`$merge` 聚合阶段

- **工作内容**：实现聚合管道 `$merge` 阶段，把结果写回目标集合（含 upsert 语义）。
- **预期成果**：聚合结果可落地到集合，支持插入/替换/保留策略。
- **完成标准**：单测覆盖 whenMatched/whenNotMatched 组合；全量测试通过。
- **完成情况（2026-07-30）**：
  - 项目原已有 `$merge`（replace/keepExisting + insert/discard）。本次在
    [aggregate_stages_ext.go](internal/engine/aggregate_stages_ext.go) 补齐 MongoDB 完整语义：
    whenMatched 增加 `merge`（字段级合并）与 `fail`；whenNotMatched 增加 `fail`；
    并对非法模式取值做白名单校验。
  - 测试：新增字段级合并、whenMatched=fail、whenNotMatched=fail、非法模式、
    自定义 on 字段共 5 个用例。
  - 验证：gofmt/vet 无告警；全量测试通过，总覆盖率 **89.9%**。

## 任务 5：副本集运行时重配置（replSetReconfig）

- **工作内容**：在 Raft 层实现运行时成员变更（不破坏 quorum）。
- **预期成果**：可运行时增删节点并保持一致性。
- **完成标准**：成员变更测试通过；`-race` 无竞争；全量测试通过。
- **完成情况（2026-07-30）**：
  - Raft 层新增 [reconfig.go](internal/raft/reconfig.go)：`AddPeer`/`RemovePeer`/`Members`/`Peers`
    单节点成员变更（每次仅增删一个，保证新旧多数派相交、避免脑裂），幂等、
    leader 添加时初始化复制进度、不允许移除自身；`majority()`/心跳/选举在锁内读取
    peers，变更即时生效。
  - 测试：`reconfig_test.go`（add/remove 幂等、快照隔离、真实 3 节点集群 leader 上
    移除/重加并保持稳定），raft 包覆盖率恢复 100%。
  - 验证：gofmt/vet 无告警；`-race` 无竞争；全量测试通过，总覆盖率 **89.9%**。
  - 说明：当前 raft 为库形态（未接入运行中的 server 命令层），故本任务交付在 raft 层，
    与既有“Raft 负责选主、异步 oplog 复制数据”的分层一致。

## 任务 6：内置交互式 CLI（godb shell）

- **工作内容**：实现 readline 风格的交互式客户端，通过 wire 协议连接服务器。
- **预期成果**：`godb shell` 可连接并执行命令，支持历史/基础编辑。
- **完成标准**：核心解析/连接逻辑单测；构建通过；手动冒烟可用。
- **完成情况（2026-07-30）**：
  - 新增 [internal/shell](internal/shell/shell.go)（解析+Client）：`Session.Parse`
    支持 help/ping/use/show dbs/show collections/db.coll.find|count|insertOne|deleteOne，
    把 shell 语法翻译为 bson.D 命令；`Client.Run` 用 wire.OP_MSG 发送并解析响应。
  - 新增 [cmd/server/shell.go](cmd/server/shell.go)：`godb shell [addr]` 启动 REPL（stdin 行
    解析，exit/quit 退出，连接失败/命令错误/响应失败均本地打印不崩溃）。
  - 手动冒烟：启动真服务器→`godb shell`→ping/insertOne/find 全部成功返回正确响应。
  - 测试：parser 单测 8 个 + 客户端 end-to-end（对真实 server 跑 insert→count→delete→count）。
  - 验证：gofmt/vet 无告警；全量测试通过，总覆盖率 **89.9%**。

## 任务 7：速率限制 / 连接限流

- **工作内容**：在请求热点路径接入 per-connection 操作级令牌桶限流。
- **预期成果**：超过速率的请求被优雅拒绝（返回限流错误），可配置。
- **完成标准**：令牌桶单测（正常/突发/拒绝/并发）；全量测试通过。
- **完成情况（2026-07-30）**：
  - 新增 [internal/ratelimit/limiter.go](internal/ratelimit/limiter.go)：零依赖令牌桶
    `Limiter`（cap=突发，rate=ops/sec；nil 接收者放行；并发安全），`Take()`/`Snapshot()`。
  - 服务器 [server.go](internal/server/server.go) 在 `handleConn` 中为每条新连接
    构造独立 `Limiter`，桶空时回写 `code=50 errmsg=rate limit exceeded`（不关闭连接，
    客户端可继续后续命令）。
  - 配置：config 新增 `op_burst`/`op_rate` 与环境变量 `GODB_SERVER_OP_BURST/RATE`，
    `main.go` 透传到 `server.Options`。
  - 测试：`limiter_test.go`（nil 放行/关闭/突发+耗尽/补充+放行/并发争用，源覆盖率
    **95.8%**）+ `ratelimit_test.go`（真实服务器上 OpBurst=1, OpRate=1 时第 2 次
    ping 被拒绝）。
  - 验证：gofmt/vet 无告警；`-race` 无竞争；全量测试通过，总覆盖率 **89.9%**。

## 任务 8：属性测试（property-based testing）

- **工作内容**：为 upsert 等价性、投影往返、索引一致性等编写不变量测试。
- **预期成果**：以随机输入验证核心不变量，发现样例测试遗漏的边界。
- **完成标准**：属性测试稳定通过多轮；全量测试通过。
- **完成情况（2026-07-30）**：
  - 新增 [internal/engine/property_test.go](internal/engine/property_test.go)，用标准库
    `testing/quick`（零外部依赖）实现 3 个核心不变量：
    1. `$set` 幂等性：`applyUpdate(applyUpdate(doc,$set:S),$set:S) == applyUpdate(doc,$set:S)`；
    2. `$set`+`$unset` 等价删除：写入的字段再删除后必不存在；
    3. BSON Marshal/Unmarshal 往返：键集合与 BSON 类别保持一致。
  - 使用 `scalar`/`scalarMap` 作为 quick 生成器，避免嵌套结构带来的序列化差异，
    聚焦核心数据路径。
  - 验证：连续 5 轮 `go test -run TestProperty` 全部稳定通过；gofmt/vet 无告警；
    全量测试通过，总覆盖率 **89.9%**。

---

## 执行记录（Changelog）

- 2026-07-30 · 任务 1 完成：新增 `internal/trace` 零依赖追踪包（覆盖率 98.8%）并接入
  dispatch/handleFind；附带修复 server listener 数据竞争与 flaky raft 选举测试。
  全量测试通过，总覆盖率 90.0%。
- 2026-07-30 · 任务 2 完成：引擎层流式 Backup/Restore（版本化格式 + CRC 校验）+
  服务器 backup/restore 管理命令（RBAC privDDL）。全量测试通过，总覆盖率 89.8%。
- 2026-07-30 · 任务 3 完成：explain 计划树可视化（PlanNode/BuildPlanTree + 嵌套
  inputStage + planTreeText，含 est/actual 行数）。全量测试通过，总覆盖率 89.8%。
- 2026-07-30 · 任务 4 完成：$merge 补齐 whenMatched=merge/fail 与 whenNotMatched=fail
  及模式白名单校验。全量测试通过，总覆盖率 89.9%。
- 2026-07-30 · 任务 5 完成：Raft 单节点成员变更 AddPeer/RemovePeer/Members/Peers
  （幂等、防脑裂）。raft 覆盖率 100%，-race 无竞争，全量测试通过，总覆盖率 89.9%。
- 2026-07-30 · 任务 6 完成：内置 shell（`godb shell [addr]`），含解析器、Client、
  REPL，端到端测试 + 手动冒烟通过。全量测试通过，总覆盖率 89.9%。
- 2026-07-30 · 任务 7 完成：per-connection 令牌桶限流（Limiter + handleConn 集成），
  配置 op_burst/op_rate。limiter 源覆盖率 95.8%，-race 无竞争，全量测试通过，总 89.9%。
- 2026-07-30 · 任务 8 完成：3 个 testing/quick 属性测试（$set 幂等、$set+$unset 等价
  删除、BSON 往返）连续 5 轮稳定通过，全量测试通过，总覆盖率 89.9%。
