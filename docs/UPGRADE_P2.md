# P2 两项功能升级报告

> 升级日期：2026-07-28  ·  范围：P2-7 WAL 崩溃恢复、P2-8 聚合增强
> 按 P2-7 → P2-8 顺序推进；每项完成后单测 + 功能验证，全量 `go test ./...` / `go vet` / `gofmt` / `golangci-lint` 均通过。

---

## P2-7 — WAL 预写日志 + 崩溃恢复确认分级

### 目标与技术要求
- 引入独立 WAL 段，写路径先写 WAL，进程崩溃重启后从 WAL 恢复“已确认但数据文件写丢失”的记录。
- 提供 checkpoint（截断 WAL），落地 `writeConcern: {j: true}` → 确认前 fsync 的 journaling 语义。
- 对既有行为透明：默认关闭（`enable_wal`），不破坏既有测试与嵌入式零摩擦体验。

### 关键变更
| 文件 | 变更 |
|------|------|
| `internal/storage/wal.go`（新增） | WAL 段：CRC+LSN 记录格式、append/sync/replay/checkpoint/close |
| `internal/storage/store.go` | Options 增 `EnableWAL`；写路径 `logWAL` 先写 WAL；Open 后 `initWAL` 恢复；Sync/Close 时 checkpoint 截断 |
| `internal/engine/engine.go` | Store 接口增 `Sync()`；引擎增 `SyncJournal()` |
| `internal/server/handlers.go` | insert/update/delete 支持 `writeConcern{j:true}` → `applyJournalConcern` 强制刷盘 |
| `internal/config/config.go`、`cmd/server/main.go` | `enable_wal` 配置项与 `GODB_STORAGE_ENABLE_WAL` 环境变量 |

### 验收结果
| 标准 | 结果 | 证据 |
|------|------|------|
| 崩溃后可从 WAL 恢复 | ✅ | `TestWALCrashRecovery`（写 WAL 未落数据文件，重启后恢复 k1/k2） |
| checkpoint 截断 WAL | ✅ | `TestWALCheckpointTruncates`（Sync 后 WAL 归零） |
| CRC 尾部损坏截断 | ✅ | `TestWALCorruptTailTruncated`（损坏尾部被跳过，完好记录仍恢复） |
| 优雅关闭无残留重放 | ✅ | `TestWALGracefulCloseNoReplay` |
| journaling 分级 | ✅ | `TestJournalRequestedParsing` / `TestInsertWithJournalConcern` / `TestDeleteWithJournalConcern` |
| 对既有行为透明 | ✅ | `TestWALDisabledNoFile`（默认不建 WAL 文件），全量测试通过 |

---

## P2-8 — 聚合增强（$bucket/$facet/$graphLookup + 外部排序溢写）

### 目标与技术要求
- 补齐常用聚合阶段：`$bucket`（区间分桶）、`$facet`（并行子管道）、`$graphLookup`（同库递归关联）。
- `$sort` 对大结果集做外部归并排序溢写（临时文件 k 路归并），避免内存爆掉；结果须与内存排序完全一致。

### 关键变更
| 文件 | 变更 |
|------|------|
| `internal/engine/aggregate_graph.go`（新增） | `$bucket` / `$facet` / `$graphLookup` 三阶段实现，复用 $group 累加器与哈希关联索引 |
| `internal/engine/aggregate_sort_spill.go`（新增） | 外部归并排序：分块排序写 run 文件 + 最小堆 k 路归并 |
| `internal/engine/aggregate.go` | 阶段注册三新阶段；`$sort` 改走 `sortMaybeSpill` |
| `internal/engine/crud.go` | 抽出 `compareDocs`，内存排序与外部归并共用，保证一致性 |

### 验收结果
| 标准 | 结果 | 证据 |
|------|------|------|
| $bucket 分桶 + default | ✅ | `TestAggBucket` / `TestAggBucketDefault` |
| $facet 并行子管道 | ✅ | `TestAggFacet`（total 计数 + bigOnes 过滤） |
| $graphLookup 递归 + maxDepth | ✅ | `TestAggGraphLookup` / `TestAggGraphLookupMaxDepth` |
| 外部排序结果正确 | ✅ | `TestSortSpillAscending` / `TestSortSpillDescending`（100/50 条乱序） |
| 外部排序与内存一致 | ✅ | `TestSortSpillConsistentWithMemory`（多级键随机数据逐条对比） |
| 端到端经聚合触发溢写 | ✅ | `TestSortSpillViaAggregate` |
| 非法参数报错 | ✅ | `TestAggStageBadArgs` |

---

## 已知边界（有意取舍）
- WAL 与数据文件均为追加日志，恢复采取“数据文件重放 + WAL 补齐 + checkpoint 幂等重放”，非分离式 redo/undo；未做 WAL 分段轮转（长时间不 checkpoint 时 WAL 会增长，可依赖 Sync/Close 或定期 checkpoint 控制）。
- `$lookup`/`$graphLookup` 仅支持同库关联，不支持 `pipeline`/`let` 子管道形式。
- 外部排序阈值/分块大小为包级变量（`spillThreshold`/`spillChunkSize`），当前固定默认值，未做运行时配置化。
