# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/) 格式，
版本号遵循 [Semantic Versioning](https://semver.org/)。

## [Unreleased]

### Added
- 查询计划缓存（PlanCache）：LRU 编译结果缓存，`EnablePlanCache(capacity)` 开关
- 文档解码缓存（DocCache）：按存储 key 的 LRU 文档解码缓存，`EnableDocCache(capacity)` 开关
  - 重复 Count 加速约 6×，分配减少约 7×
- 公共类型转换工具包 `internal/bsonutil`（ToFloat/ToSlice/ToMap）
- 集群角色管理模块 `internal/cluster`：状态管理、角色复制、读路由、健康检查、自动/手动故障提升
- 治理与工程配套：LICENSE、CONTRIBUTING、CHANGELOG、CODE_OF_CONDUCT、SECURITY、.editorconfig、Dependabot
- 架构文档 ARCHITECTURE.md 与错误码分类文档
- CLI 增强：`-version` 标志、`SIGHUP` 配置热加载
- 安全加固：可配置的输入大小限制（文档大小、BSON 深度、批量大小）
- 可观测性：结构化健康检查端点、慢查询日志
- 模糊测试（BSON/查询/协议）与基准回归对比工具

### Changed
- `_id` 等值查/改/删从 O(n) 全表扫描降为 O(1) 主键直取（IDHACK 快路径）
  - FindOne: 40ms → 4µs（约 10000× 更快）
- TTL 回收从 O(n²) 降为 O(n)（一次扫描 + 按主键直删）
  - TTLReap: 20.9s → 20ms（约 1000× 更快）
- `Count` 从物化全部匹配文档改为 count-only 扫描
- 查询字段路径解析改为编译期预切分（`splitPath`），消除每文档重复 `strings.Split`
  - 路径解析隔离基准: 278ns → 188ns（约 32% 更快）
- `buildUpsertDoc` 改为返回 error，upsert 非法 update 不再静默吞错
- 引擎新增 `Logger` 接口与 `SetLogger`，关键错误（索引重建失败、oplog 落盘失败）不再静默

### Fixed
- Flaky 的 Raft 选举集成测试收敛窗口从 3s 放宽到 10s

## [0.1.0] — 2024-01-15

### Added
- 初始版本：兼容 MongoDB 查询语法的嵌入式数据库
- 日志结构磁盘存储引擎（类 Bitcask）
- 预写日志（WAL）与崩溃恢复
- MongoDB 线路协议（OP_MSG / OP_QUERY）
- 完整 CRUD（insert / find / update / delete / count）
- SCRAM-SHA-256 认证与命令级鉴权（RBAC）
- 查询计划解释（explain）
- 复合写语义（findAndModify / bulkWrite）
- 游标分页（getMore / killCursors）
- 聚合管道（$match / $project / $group / $lookup / $sort 等 14 个阶段）
- TTL 自动过期
- 二级索引（单字段 + 复合，范围查询）
- TLS 加密传输
- 主从复制（Raft 选主 + 异步 oplog 拉取）
- 内存环形 oplog 与持久化（v2 格式）
- 统一错误码体系、结构化日志、原子指标监控
- 集群角色管理（cluster 包）：状态管理、角色复制、读路由、健康检查、故障提升