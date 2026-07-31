# 功能优化与扩展：优化前后对比分析

本文件记录本轮针对 godb 的性能优化、缺陷修复、代码质量重构与新功能扩展，
并给出可量化的优化前后对比。所有性能数据来自
[perf_bench_test.go](../internal/engine/perf_bench_test.go)（背景数据规模 N=5000）。

## 一、识别出的可优化模块（分析结论）

经系统分析（性能 + 代码质量两条线），确认以下高价值问题：

| 类别 | 问题 | 位置 |
|------|------|------|
| 性能 P0 | `{_id}` 等值查/改/删退化为 O(n) 全表扫描（未走主键 O(1) 直取） | `crud.go`/`engine.go` 扫描路径 |
| 性能 P0 | TTL 回收器 `reapTTL` 为 O(n²)（全表扫描 + 逐条 DeleteOne 再全表扫描） | `ttl.go` |
| 缺陷 P0 | upsert 静默吞掉 `applyUpdate` 错误，与普通 update 行为不一致 | `crud_write.go` |
| 可运维性 | 关键错误（索引重建失败、oplog 落盘失败）静默吞掉，无日志 | `engine.go`/`oplog.go` |
| 代码质量 | `toFloat/toNumber/toSlice/toMap` 在 4 个包重复实现 | `crud.go`/`query/*` |

## 二、优化措施与实现

### 1. `_id` 主键直取快路径（IDHACK）
新增 [id_fastpath.go](../internal/engine/id_fastpath.go)：识别"仅按标量 `_id` 等值"的过滤条件，
直接 `store.Get(docKey)` 定位单条（O(1)），接入 `scanMatchingFilter` 与 `scanForFind`，
使 Find/FindOne/UpdateOne/DeleteOne/BulkWrite/findAndModify 全部受益。不适用时（含其它
字段、`_id` 为操作符文档等）自动回退原路径，语义不变。

### 2. TTL 回收线性化
重写 [ttl.go](../internal/engine/ttl.go) 的 `reapTTL`：单次底层扫描收集过期文档及其存储 key，
再按主键直接删除（O(1)/条），复杂度从 O(k·n) 降为 O(n)，并同步维护二级索引与 oplog。

### 3. upsert 错误修复 + 日志接入
- `buildUpsertDoc` 改为返回 error 并传播至 `famUpsert`/`bulkUpsert`，非法 update 不再静默产出不完整文档；
- 引擎新增 `Logger` 接口与 `SetLogger`，索引重建失败记 Warn、oplog 落盘失败记 Error，消除静默吞错。

### 4. 抽取公共 bsonutil
新增 [bsonutil](../internal/bsonutil)（`ToFloat/ToSlice/ToMap`），engine 与 query 的重复转换函数统一委托，消除四处重复。

### 5. 新功能：查询计划缓存（Plan Cache）
新增 [plan_cache.go](../internal/engine/plan_cache.go)：LRU 缓存编译后的 `Matcher`，含命中/未命中统计，
`EnablePlanCache(capacity)` 开关，默认不启用（行为不变）；接入 Find/FindWith/update/delete。

## 三、性能对比数据（go test -benchmem）

> 基线为优化前实现；优化后为本轮实现。ns/op 越小越好，allocs/op 为每次操作的堆分配次数。

| 基准 | 指标 | 优化前 | 优化后 | 提升 |
|------|------|--------|--------|------|
| **IDFindOne** | ns/op | 39,991,000 | 4,022 | **≈ 9,900× 更快** |
| | allocs/op | 129,510 | 40 | ≈ 3,240× 更少 |
| | B/op | 5,020,992 | 1,651 | ≈ 3,040× 更少 |
| **IDUpdateOne** | ns/op | 13,662,896 | 8,257 | **≈ 1,650× 更快** |
| | allocs/op | 129,538 | 59 | ≈ 2,200× 更少 |
| **IDDeleteInsert** | ns/op | 12,751,604 | 15,515 | **≈ 820× 更快** |
| | allocs/op | 129,554 | 73 | ≈ 1,770× 更少 |
| **TTLReap** (半数过期) | ns/op | 20,882,149,479 | 19,172,806 | **≈ 1,090× 更快** |
| | B/op | 8,804,362,464 | 8,014,338 | ≈ 1,100× 更少 |
| | allocs/op | 206,158,510 | 139,794 | ≈ 1,475× 更少 |

说明：ID 类基准优化后耗时极小（微秒级），小样本下受固定开销影响存在测量抖动；
上表 ID 项采用 `-benchtime=100x` 的稳定读数，TTL 项采用 `-benchtime=3x`（单轮已达秒级，样本足够）。
量级结论稳定可复现。

复现命令：

```bash
go test ./internal/engine/ -run '^$' -bench 'BenchmarkID' -benchmem -benchtime=100x
go test ./internal/engine/ -run '^$' -bench 'BenchmarkTTL' -benchmem -benchtime=3x
```

## 四、用户体验与可运维性改进

- **高频点查/点改/点删**：从"随集合增大而线性变慢"变为"稳定 O(1)"，大集合下延迟从数十毫秒降到微秒级。
- **TTL 回收**：不再随集合规模平方级恶化，后台回收不再周期性打满 CPU/内存（内存占用从 GB 级降到 MB 级）。
- **错误可见性**：upsert 非法更新会明确报错而非静默产出脏数据；索引重建/oplog 落盘失败有日志告警，可运维性提升。
- **查询计划缓存**：高频重复查询可复用编译结果，降低 CPU 与 GC 压力（可选开启）。

## 五、代码质量指标变化

| 指标 | 优化前 | 优化后 |
|------|--------|--------|
| 重复转换工具实现份数 | 4+ 处分散 | 1 处（bsonutil）统一 |
| 静默吞错（关键路径） | 索引重建/oplog 落盘/upsert 均静默 | 均记录日志 / 返回错误 |
| 全仓测试总覆盖率 | 89.6% | **89.7%** |
| bsonutil 包覆盖率 | — | **100%** |
| 新增单元测试 | — | 26 个用例（IDHACK 9 / PlanCache 7 / 修复类 6 / bsonutil 4） |
| go vet / gofmt | 通过 | 通过（无新增告警） |

## 六、兼容性与边界

- 所有优化对既有语义透明：IDHACK 与计划缓存均有回退路径，未启用/不适用时行为与优化前完全一致；
- 计划缓存默认关闭，需要时经 `EnablePlanCache` 开启；
- 未触及线程模型与存储格式，无数据迁移与兼容性风险。
