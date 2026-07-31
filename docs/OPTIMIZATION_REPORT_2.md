# 功能优化与扩展：第二轮对比分析

本文档记录第二轮优化，聚焦上一轮分析中已识别但尚未处理的查询层热点。与首轮
（`_id` 主键快路径、TTL 线性化、upsert 修复、bsonutil、查询计划缓存，见
[OPTIMIZATION_REPORT.md](./OPTIMIZATION_REPORT.md)）不重叠。

## 一、本轮优化项

| 类别 | 问题 | 位置 |
|------|------|------|
| 性能 | 字段路径解析每文档都 `strings.Split`（批量匹配热点重复切分） | `query/value.go`、`query/condition.go` |
| 性能/内存 | `Count` 通过 `Find` 物化全部匹配文档再取 `len`，内存峰值高 | `engine/crud.go` |

## 二、实现要点

### 优化 A：编译期预切分字段路径
- `value.go` 新增 `splitPath`（编译期一次切分）与 `resolveFieldParts`（按预切分段解析）；
- 5 类字段条件节点（`fieldCond`/`existsCond`/`sizeCond`/`allCondField`/`elemMatchCond`）
  新增 `parts []string` 字段，在 `matcher.go` 编译时通过 `newFieldCond`/`splitPath` 预填充；
- `match` 时改用 `resolveFieldParts`，消除每文档、每字段条件的重复 `strings.Split` 与切片分配。
- 语义完全不变：`resolveField` 保留为 `splitPath+resolveFieldParts` 的组合，导出的
  `ResolveField` 行为一致。

### 优化 B：Count 专用计数扫描
`Count` 重写为 count-only：
- 空过滤 / 一般过滤：全表扫描仅计数（`countMatching`），不再物化 `[]bson.M` 结果切片；
- `_id` 等值：走主键直取快路径（命中 1 / 未命中 0）；
- 命中二级索引：仅对候选主键计数并复核过滤，避免全表扫描。

## 三、性能对比数据

### 路径解析（隔离基准，`query` 包，200000x）

| 基准 | ns/op | B/op | allocs/op |
|------|-------|------|-----------|
| 优化前（每次 split）`ResolveFieldSplitEachTime` | 278.4 | 208 | 10 |
| 优化后（预切分复用）`ResolveFieldPrecut` | **188.4** | **128** | **8** |
| 编译后匹配器整体 `CompiledMatcherNested` | 199.5 | 128 | 8 |
| **改善** | **≈ 32% 更快** | **≈ 38% 更省** | **-2 allocs** |

> 隔离基准排除了存储与 BSON 解码开销，清晰反映路径预切分本身的收益。

### 端到端（`engine` 包全表扫描，N=5000，20x）

| 基准 | 指标 | 优化前 | 优化后 | 改善 |
|------|------|--------|--------|------|
| MatchNestedPath | allocs/op | 261,371 | 245,694 | ≈ 6% |
| | B/op | 11,908,018 | 11,504,089 | ≈ 3% |
| CountFiltered | allocs/op | 231,937 | 219,767 | ≈ 5% |
| | B/op | 11,289,305 | 10,854,616 | ≈ 4% |

**诚实说明**：在端到端全表扫描基准中，单文档 `bson.Unmarshal` 是主导开销，路径预切分
与 Count 免物化的收益被其稀释，故整体改善为个位数百分比。真正的数量级收益体现在
两种场景：(1) 高频重复匹配（路径解析基准 -32%）；(2) 大结果集 Count 的内存峰值——
免去了物化整个结果切片（结果集越大、节省越显著）。

复现命令：

```bash
go test ./internal/query/  -run '^$' -bench 'ResolveField|CompiledMatcherNested' -benchmem -benchtime=200000x
go test ./internal/engine/ -run '^$' -bench 'MatchNestedPath|Count' -benchmem -benchtime=20x
```

## 四、代码质量与体验改进

- **可读性/可维护性**：路径切分逻辑集中于 `splitPath`，条件节点统一持有 `parts`，
  语义清晰；`Count` 各路径（空/快路径/索引/全表）分层明确并有中文注释。
- **正确性**：新增 12 个单测覆盖路径解析等价性、嵌套/数组/缺失路径、Count 与 Find
  的数量一致性、索引命中计数、非法过滤报错、空集合边界。
- **兼容性**：全部为内部实现优化，对外行为与 API 不变，无数据迁移风险。

## 五、质量指标

| 指标 | 优化前 | 优化后 |
|------|--------|--------|
| 全仓测试总覆盖率 | 89.7% | 89.7% |
| query 包覆盖率 | 85.7% | 85.8% |
| 新增单元测试 | — | 12 个（路径 5 / Count 7）+ 3 个隔离基准 |
| go vet / gofmt / 全量测试 | 通过 | 通过 |
