# godb 架构设计（ARCHITECTURE）

本文档面向想要**学习数据库内核实现**的读者，解释 godb 的整体架构、关键设计决策
及其权衡（trade-off）。它回答的是"为什么这样设计"，而非"有哪些 API"（后者见
[docs/API.md](./API.md)）。

## 1. 全局视图

godb 是一个用 Go 从零实现、兼容 MongoDB 线路协议的数据库。客户端（mongosh /
官方驱动）通过 TCP 上的 `OP_MSG` 协议与之通信。整体分为四层，依赖方向自上而下：

```
          MongoDB 驱动 / mongosh
                   │  Wire Protocol: OP_MSG（BSON 命令文档）
                   ▼
   ┌───────────────────────────────────────┐
   │  server（网络层）+ wire（协议编解码）    │  连接管理、并发、命令分发、鉴权
   └───────────────────┬───────────────────┘
                       ▼
   ┌───────────────────────────────────────┐
   │  engine（引擎层）                        │  集合抽象、CRUD、聚合、索引、oplog
   └─────┬───────────────────────────┬──────┘
         ▼                           ▼
   ┌──────────────┐          ┌──────────────────┐
   │ query（查询） │          │ storage（存储）    │
   │ 条件树匹配    │          │ 日志结构 KV + WAL  │
   └──────────────┘          └──────────────────┘

   横切基础设施：config / logger / metrics / errs / auth / monitor / raft / cluster
```

**分层原则**：上层依赖下层，下层不反向依赖上层；跨层通过接口（如 `engine.Store`）
解耦，便于测试替换（fault injection）。这是本项目最重要的可测试性设计。

## 2. 一条命令的完整数据流

以 `db.users.find({age: {$gte: 18}})` 为例：

1. **wire 层**：`ReadMessage` 从 TCP 读取 `OP_MSG` 帧（校验 messageLength ≤ 48MB），
   解析出 BSON 命令文档 `bson.D`。
2. **server 层**：`dispatch` 取命令名 `find` → 鉴权（若启用）→ 事务路由 → 分发到
   `handlers.go` 的 find 处理器；处理完成后计时，超阈值写慢查询日志与 `system.profile`。
3. **engine 层**：`Collection.Find` → `compileFilterWithCache` 把过滤条件编译为
   `query.Matcher`（命中计划缓存则复用）→ `scanForFind` 选择执行路径。
4. **执行路径选择**（关键优化点）：
   - `{_id: x}` 等值 → **IDHACK 主键直取**（O(1)，`store.Get`）；
   - 命中二级索引 → **IXSCAN**（按索引定位候选主键，matcher 复核）；
   - 否则 → **COLLSCAN**（全表扫描，逐文档解码 + matcher 匹配）。
5. **storage 层**：`Scan`/`Get` 从日志结构文件读取 BSON 字节。
6. 结果经游标分批（`batchSize`）编码回 `OP_MSG` 响应返回客户端。

## 3. 关键设计决策与权衡

### 3.1 为什么存储层用日志结构（类 Bitcask）而非 B-Tree？

- **决策**：追加写数据文件 + 内存 `keydir`（key → 文件偏移）哈希索引。
- **权衡**：
  - ✅ 写入是顺序追加，写吞吐高（实测单文档插入约 8µs）；主键点查是内存哈希 O(1)。
  - ✅ 实现简单、易于讲解崩溃恢复与压缩（compaction）机制——**教学友好**。
  - ❌ 全部 key 常驻内存，数据集受内存限制；范围扫描需额外结构。
  - ❌ 空间放大：更新/删除产生旧版本，需 compaction 回收。
- **对比 MongoDB**：官方用 WiredTiger（B-Tree + LSM 可选），支持磁盘态索引与
  MVCC 事务，功能更全但实现复杂度远高。godb 选择 Bitcask 是**为学习清晰度让路**。

### 3.2 为什么二级索引是内存态？

- **决策**：索引倒排桶在内存中维护，索引**目录**（字段定义）持久化；重启时回填重建。
- **权衡**：避免实现磁盘态 B-Tree 的复杂度，同时保留"索引加速查询"的核心教学点。
  代价是重启需回填、索引内存占用随数据增长。

### 3.3 为什么崩溃恢复用 WAL + checkpoint？

- **写路径**：先写 WAL（CRC + LSN）→ 再写数据文件；确认前可选 `fsync`（`writeConcern{j:true}`）。
- **恢复**：重启时先重放数据文件重建 keydir，再重放 WAL 中数据文件尚未包含的记录，
  实现"已写 WAL 即不丢失"；数据落盘后 checkpoint 截断 WAL。
- **教学点**：这是理解"数据库如何保证持久性（Durability）"的最小可用模型。

### 3.4 为什么查询用"条件树"而非解释器/字节码？

- **决策**：`query.Compile` 把过滤 BSON 编译为 `condition` 接口的树（组合模式），
  每个操作符（`$gt`/`$in`/`$elemMatch`…）是一个节点，`Match(doc)` 递归求值。
- **权衡**：组合模式直观、易扩展新操作符——教学与可维护性优先；相比字节码 VM
  性能略低，但通过**编译期预切分字段路径**（`splitPath`）等手段缓解热点开销。

### 3.5 为什么复制用 Raft + 异步 oplog？

- **决策**：`raft` 包实现选主/日志复制（教学用途，100% 覆盖率），角色变化驱动
  引擎的 primary/secondary 切换；数据复制走异步 oplog 拉取重放。
- **权衡**：Raft 保证**选主的强一致**，而数据复制是**最终一致**（异步）——这是
  性能与一致性的经典折中，也便于分别讲解"共识"与"复制"两个独立概念。

### 3.6 性能优化的分层缓存

- **PlanCache**：缓存编译后的 Matcher，避免相同过滤反复编译。
- **DocCache**：按存储 key 缓存"原始字节 + 解码文档"，用 `bytes.Equal` 校验失效，
  仅用于只读匹配路径（如 Count），使重复扫描省去重复 `bson.Unmarshal`（实测约 6×）。
- **教学点**：展示"缓存的正确性边界"——共享解码结果只能给只读路径，写路径必须独立解码。

## 4. 并发模型

- 每个客户端连接一个 goroutine（受 `max_connections` 信号量限制）。
- 存储层单次 `Put`/`Delete`/`Get` 自身并发安全（内部锁）；引擎层用 `writeMu`
  串行化"读-改-写"复合操作（findAndModify / bulkWrite 单操作）保证原子性。
- 缓存（PlanCache/DocCache）、指标、profiler 均为并发安全（互斥锁/原子量），
  全量测试可用 `make test-race` 验证无数据竞争。

## 5. 安全边界

- 认证（SCRAM-SHA-256）与 TLS 均**可选、默认关闭**，仅建议内网/开发免认证使用；
- 命令级鉴权（RBAC）通过 `auth_enable` 启用；
- 输入限制：wire 层限制单消息 ≤ 48MB，引擎层限制单文档 ≤ 16MB、批量条数上限，
  防止超大输入耗尽内存（DoS）。详见 [SECURITY.md](../SECURITY.md)。

## 6. 已知取舍（有意为之）

详见 [README 的"已知限制"](../README.md#已知限制)。核心是：**功能完整性让位于
实现清晰度**——每个模块都以"能讲清楚一个数据库概念"为目标，而非追求生产级完备。

## 7. 从哪里开始读代码

建议阅读顺序（由浅入深）：

1. `internal/storage/store.go` — 最小可用的 KV 存储，理解数据如何落盘。
2. `internal/query/matcher.go` + `condition.go` — 查询如何编译与匹配。
3. `internal/engine/crud.go` — 集合 CRUD 如何组合存储与查询。
4. `internal/wire/` + `internal/server/dispatch.go` — 协议与命令分发。
5. `internal/raft/` + `internal/engine/replication.go` — 复制与共识。

每一层都有配套的 `_test.go`，测试本身就是最好的用法文档。
