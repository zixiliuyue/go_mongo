# 集群角色管理与高可用设计（cluster 包）

本文件说明 godb 的 primary/secondary 角色管理与高可用能力，实现见
[internal/cluster](../internal/cluster)。它在引擎层既有的角色语义与写保护
（[replication_role.go](../internal/engine/replication_role.go)）、异步 oplog 复制
（[replication.go](../internal/engine/replication.go)）与 Raft 选主集成
（[raft_integration.go](../internal/engine/raft_integration.go)）之上，补齐了
**集群状态管理、角色复制、读路由、健康检查与自动/手动故障提升**的完整闭环。

## 1. 验收指标

| 指标 | 取值 | 达成方式 |
|------|------|----------|
| 最大切换中断 max_downtime | **< 5s** | 健康检查周期 1s × 失败阈值 3 ≈ 3s 检测 + 亚毫秒级内存角色翻转 |
| 数据一致性 consistency_level | **最终一致** | 异步 oplog 复制；读路由默认过滤同步落后超阈值的从节点 |
| 监控与日志 | 完整 | Metrics（切换/探活/路由/耗时）+ 结构化日志 |

> 说明：`max_downtime` 与 `consistency_level` 原始请求为占位符，按推荐默认（<5s /
> 最终一致）实现；参数均可通过 `CoordinatorConfig` 调整。

## 2. 模块组成

| 文件 | 组件 | 职责 |
|------|------|------|
| `state.go` | `ClusterState` | 线程安全维护各节点角色/健康/同步进度，提供一致快照 |
| `role_replication.go` | `RoleReplicator` | 版本化（epoch）角色视图广播，高版本覆盖低版本，保证一致认知 |
| `router.go` | `ReadRouter` | 从节点读路由：轮询/随机负载均衡 + 一致性哈希粘性路由 |
| `health.go` | `HealthChecker` | 可插拔 Pinger 周期探活，失败阈值判定上下线，primary 下线回调 |
| `failover.go` | `FailoverManager` | 自动/手动故障提升，选同步最新从节点，串行化防多主 |
| `metrics.go` | `Metrics` | 角色切换、探活、路由分布、切换耗时指标 |
| `coordinator.go` | `Coordinator` | 门面：组装以上组件，形成"检测→提升→复制"闭环 |

## 3. 核心机制

### 3.1 集群状态管理

`ClusterState` 是所有决策的单一事实来源，维护每个节点的 `Role/Health/AppliedOp`
（同步进度）。对外只暴露值拷贝快照，避免数据竞争。`HealthySecondaries()` 综合
"角色=secondary、健康=Up、同步落后≤阈值"筛选可读从节点。

### 3.2 角色复制（一致认知）

角色配置带单调递增版本号 `epoch`。角色变更后由权威节点 `ExportRoleView()` 导出视图
并广播；接收方 `ApplyRoleView()` 仅当 `epoch` 更高时才接受覆盖，杜绝陈旧视图回退，
实现最终一致的角色认知。

### 3.3 读路由（负载均衡 + 一致性哈希）

- **轮询/随机**：在健康从节点间均衡分发读流量；
- **一致性哈希**：按 routeKey（会话/分片键）做粘性路由——同键稳定落同节点（利于缓存），
  节点增删时仅少量键重映射（虚拟节点提升均匀度）；
- **回退**：无健康从节点时可选回退 primary，保证读可用。

### 3.4 健康检查与故障提升

- `HealthChecker` 每 `Interval` 探活一轮，连续失败达 `FailThreshold` 判定 Down；
- primary 转 Down 时回调 `Coordinator.onPrimaryDown` → `FailoverManager.PromoteAuto`；
- **候选选择**：健康从节点中取 `AppliedOp` 最大者（数据最新、丢失最少），同值按 ID
  字典序取最小（确定性）；
- **手动提升**：`PromoteManual(targetID)` 供运维触发（计划维护/演练）；
- 提升先降级旧主再升级新主，避免中间态双主；全程串行化。

### 3.5 高可用闭环

```
HealthChecker(探活) --primary down--> FailoverManager(选主+提升)
        ^                                      |
        |                                 RoleReplicator(广播新视图)
   ClusterState <---------- 一致认知 ----------+
```

## 4. 使用示例

```go
coord := cluster.NewCoordinator(cluster.CoordinatorConfig{
    SelfID:           "n0",
    Pinger:           myPinger,        // TCP/RPC/HTTP 探活
    RoleTransport:    myRoleTransport, // 角色视图广播
    Strategy:         cluster.StrategyConsistentHash,
    HealthInterval:   time.Second,
    FailThreshold:    3,
    SyncLagThreshold: 1000,            // 从节点落后 >1000 opTime 不参与读
    PrimaryFallback:  true,
    Logger:           logg,
    RoleView: func(ev cluster.PromotionEvent) {
        // 驱动本地引擎角色切换：新主 Promote，其余 Demote
    },
})
coord.AddNode("n0", "10.0.0.1:27017", cluster.RolePrimary)
coord.AddNode("n1", "10.0.0.2:27017", cluster.RoleSecondary)
coord.Start()
defer coord.Stop()

target, ok := coord.RouteRead("session-42") // 选从节点读
coord.PromoteManual("n1")                    // 手动提升
snap := coord.Metrics().Snapshot()           // 监控指标
```

## 5. 测试

单测覆盖率 **99.5%**，`-race` 无数据竞争。用例覆盖：

- 状态管理增删查、探活阈值、快照排序、同步延迟过滤；
- 角色复制的高/低/同版本合并、广播成功/跳过自身/单点失败；
- 路由轮询均匀性、随机覆盖、一致性哈希粘性与最小重映射、回退；
- 健康检查阈值上下线、primary 下线回调、后台启停幂等；
- 自动提升选最新从节点/同值 ID 决胜/无候选、手动提升成功与各错误分支；
- **端到端自动故障提升并测量切换中断时间 < 5s**（`TestCoordinatorAutoFailoverDowntime`）。

运行：

```bash
go test ./internal/cluster/ -race -cover
```

## 6. 边界与后续

- 本包提供高可用**机制**，角色复制/探活的具体网络实现（`RoleTransport`/`Pinger`）
  由调用方按部署环境注入；
- 与强一致选主（Raft）可组合：将 Raft 的 leader 变化接入 `RoleView` 回调即可用
  多数派仲裁替代基于健康检查的提升，满足更强一致性要求。
