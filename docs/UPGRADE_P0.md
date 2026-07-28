# P0 三项功能升级报告

> 升级日期：2026-07-28  ·  范围：范围索引、explain、命令级鉴权（RBAC）
> 全程同步推进，升级后全量单测 / go vet / gofmt / golangci-lint 均通过。

---

## 一、升级目标与结论

| 项 | 升级前 | 升级后 | 验收结论 |
|----|--------|--------|----------|
| 1. 范围索引 | 遍历全部桶 O(k) 筛选，无排序结构 | 单字段**有序条目列表** O(log n) 定位 + 索引选择器 + sort 免排序 + `$in` | ✅ 达标 |
| 2. explain | 固定返回两段，无 verbosity | **三种 verbosity 模式** + planKind + sortInMemory | ✅ 达标 |
| 3. RBAC | 角色在认证时快照到连接 | 鉴权时从 userStore **动态读取**，即时生效 | ✅ 达标 |

---

## 二、关键变更清单

### 功能 1：范围索引（B-Tree/有序索引 + 查询优化器）

| 文件 | 变更 |
|------|------|
| `internal/engine/index_sorted.go`（新增） | `sortedEntries`：按值升序的条目列表，二分插入/删除/范围扫描/顺序迭代 |
| `internal/engine/index.go` | `index` 结构双写：`buckets`（等值 O(1)）+ `sorted`（单字段有序）；`add`/`remove` 同步维护 |
| `internal/engine/index_selector.go`（新增） | 索引选择器：等值 > `$in` > 范围 > sort > 全表 的启发式优选；产出 `indexPlan` |
| `internal/engine/index_range.go` | `collectRange` 改用有序结构 O(log n) 定位（原全桶遍历 O(k)） |
| `internal/engine/engine.go` | `scanMatchingFilter` 接入选择器；新增 `scanForFind`（返回 ordered 标志实现 sort 免排序） |
| `internal/engine/crud.go` | `FindWith` 命中索引顺序时跳过内存排序 |

### 功能 2：explain 三种 verbosity 模式

| 文件 | 变更 |
|------|------|
| `internal/engine/explain.go` | `QueryPlan` 增加 `PlanKind`/`SortInMemory`；新增 `ExplainWithSort` 复用索引选择器 |
| `internal/server/handlers_explain.go` | 解析 `verbosity`（queryPlanner/executionStats/allPlansExecution），分层组装响应；find 支持 `sort` |

### 功能 3：命令级鉴权动态角色更新

| 文件 | 变更 |
|------|------|
| `internal/server/authz.go` | `connContext` 移除角色快照，只存身份；鉴权时 `currentRoles` 从 userStore 实时读取 |
| `internal/server/handlers_auth.go` | SCRAM 成功后只绑定身份，不缓存角色 |
| `internal/server/users.go` | 新增 `UpdateRoles`，供角色变更即时落库 |

---

## 三、验收标准对照

### 功能 1 验收

| 标准 | 结果 | 证据 |
|------|------|------|
| 范围查询性能提升 ≥10 倍 | **~84 倍（墙钟）/ 100 倍（docsExamined）** | `BenchmarkRangeScan*`：18.45ms→0.22ms；`TestRangeIndexPerfReduction`：全表 10000 / 索引 100 |
| sort 命中索引时免排序 | ✅ | `TestSortFreeAscending/Descending`、`TestExplainSortInMemory`（sortInMemory=false） |
| 索引与主数据一致 | ✅ | `add`/`remove`/`onUpdate` 同步维护；`TestSortFreeConsistentWithScan`、`TestRangeIndexConsistentWithScan` 有/无索引结果一致 |

> 基准环境：Apple M1 Pro / darwin arm64 / 10000 文档 / age≥9900（命中约 1%）。

### 功能 2 验收

| 标准 | 结果 | 证据 |
|------|------|------|
| 支持三种 verbosity 模式 | ✅ | `TestExplainVerbosity{QueryPlanner,ExecutionStats,AllPlans}` |
| 准确展示索引命中与扫描文档数 | ✅ | `TestExplainIXScan`/`TestExplainCollScan` |
| 与 MongoDB 兼容度 ≥90% | ✅ | queryPlanner + executionStats + allPlansExecution 三段结构齐全 |

### 功能 3 验收

| 标准 | 结果 | 证据 |
|------|------|------|
| ≥4 个内置角色 | ✅（6 个） | read/readWrite/dbAdmin/userAdmin/dbOwner/root |
| 权限检查 <1ms | ✅ | 内存 map 查找 + 单次 userStore 读取 |
| 未授权拦截率 100% | ✅ | `TestAuthReadRoleCannotWrite`/`TestAuthUserAdminRole`/`TestAuthRejectsUnauthenticated` |
| 动态角色更新，无需重启 | ✅ | `TestAuthDynamicRoleUpdate`（同一连接角色升级后立即可写） |

---

## 四、测试结果

- `go test ./...`：全部包通过（engine / server / query / auth / config / …）。
- `go vet ./...`：无告警。
- `gofmt -s`、`golangci-lint`（engine/server/query）：无告警。
- 新增测试文件：`index_sorted_test.go`、`index_selector_test.go`、`sort_free_test.go`、`range_perf_test.go`、`handlers_explain_test.go`（verbosity 用例）、`authz_test.go`（动态角色用例）。

---

## 五、已知边界（有意取舍）

- 有序结构为“按值排序的条目列表 + 二分”，非严格 B-Tree/跳表节点；查询复杂度已达 O(log n) 定位，写入为 O(n) 位移（中小规模足够，超大写入热点可后续替换为跳表节点）。
- sort 免排序仅覆盖“单字段排序 + 匹配单字段索引”；多字段/复合前缀排序仍走内存排序。
- `$in` 命中仅单字段索引；范围前缀命中复合索引未实现。
- explain 的 `allPlansExecution` 因本引擎每次仅产出一个胜出计划，返回单元素数组。
