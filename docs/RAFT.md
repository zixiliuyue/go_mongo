# Raft 分布式共识（跨节点选主与多数派仲裁）

本文件说明 godb 内置的简化版 Raft 实现（位于 `internal/raft`），包括设计目标、
协议机制、模块结构、使用方法与故障场景行为。

## 1. 设计目标

在多节点部署下提供：

- **自动选主**：集群启动或 leader 故障后，自动选举出唯一的主节点（leader）。
- **多数派仲裁**：选举当选与日志提交都要求集群多数派（N/2+1）确认，任意两个多数派
  必然相交，从而避免脑裂与数据分歧。
- **容错**：容忍少于半数的节点故障或网络分区；少数派分区不可提交（保证安全性），
  多数派分区可继续服务（保证活性）。
- **与引擎解耦**：写入路径无需感知 Raft 细节，仅通过引擎复制角色守卫实现
  "只有 leader 可写"。

## 2. 协议机制

### 2.1 角色与任期

节点有三种角色：`Follower`、`Candidate`、`Leader`。任期（term）是单调递增的逻辑时钟，
每次选举递增。所有 RPC 都携带任期，节点收到更高任期立即降级为 follower（保证陈旧
leader 自动退位）。

### 2.2 领导人选举

- follower 在随机选举超时 `[min, 2*min)` 内未收到有效心跳，转为 candidate 并自增任期、
  投票给自己、向所有 peer 发送 `RequestVote`。
- 投票约束（保证选举安全）：
  1. **每任期最多一票**：`votedFor` 记录本任期已投对象；
  2. **日志不比自己旧才投票**：先比较最后日志任期，任期相同再比索引。
- candidate 获得多数派选票即成为 leader，立即广播心跳确立权威。
- 选举超时随机化用于降低选票分裂概率。

### 2.3 日志复制与多数派提交

- 客户端通过 `Propose` 向 leader 提交命令；leader 追加到本地日志并经 `AppendEntries`
  复制到 peer。
- leader 依据多数派 `matchIndex` 推进 `commitIndex`（取多数派中位数），且仅提交
  **当前任期**产生的日志（Raft 论文 5.4.1 节约束，防止已提交日志被覆盖）。
- follower 通过 `AppendEntries` 的一致性检查（`PrevLogIndex`/`PrevLogTerm`）保证日志
  连续；冲突则截断并重试。

## 3. 模块结构

| 文件 | 职责 |
|------|------|
| `internal/raft/transport.go` | RPC 消息类型、角色、`Transport` 接口、`MemoryNetwork`（支持 `Isolate`/`Reconnect` 模拟分区） |
| `internal/raft/transport_tcp.go` | `TCPTransport`：基于 TCP + JSON 的真实跨节点通信（服务端 + 客户端） |
| `internal/raft/storage.go` | `Storage` 接口、`MemoryStorage`、`FileStorage`（持久状态原子落盘） |
| `internal/raft/node.go` | 节点核心状态、生命周期（`Start`/`Stop`）、持久状态加载与 `persist()` |
| `internal/raft/election.go` | 选举计时器、`RequestVote`/`AppendEntries` 处理、心跳循环、提交推进 |
| `internal/raft/propose.go` | 客户端提案入口 `Propose` 与 `WaitCommit` |
| `internal/raft/cluster.go` | 集群装配辅助（`NewCluster`），便于测试与本地演示 |
| `internal/engine/raft_integration.go` | 将 Raft 角色变化绑定到引擎 `Promote`/`Demote` |

## 3.1 持久状态（崩溃恢复与选举安全）

Raft 的安全性依赖三项状态在崩溃重启后不丢失（论文 Figure 2）：

- `currentTerm`、`votedFor`、`log`。

其中 `votedFor` 尤为关键：若丢失，节点重启后可能在**同一任期二次投票**，导致一个任期
选出两个 leader，破坏选举安全性。为此：

- 每次修改上述状态后立即调用 `persist()` 落盘（`startElection`、`becomeFollower`、
  投票、日志新增/覆盖/截断、`Propose`）；
- `FileStorage` 采用"写临时文件 + fsync + 原子 rename"，保证崩溃时状态文件不被写坏；
- 节点构造时从 `Storage` 恢复状态，重启后继续遵守已有的任期与投票承诺。

## 3.2 网络传输

`Transport` 接口抽象节点间 RPC，提供两种实现：

- `MemoryNetwork`：进程内内存传输，用于确定性测试（可 `Isolate`/`Reconnect` 模拟分区）；
- `TCPTransport`：基于 TCP 的真实跨节点传输，RPC 以 JSON 编码，短连接、拨号超时 3 秒，
  目标不可达返回 error。每个节点由 `Start()` 启动服务端监听、作为客户端向 peer 发起调用。

## 4. 使用方法

### 4.1 与引擎集成

```go
eng := engine.New(store, m)
_ = eng.EnableOplogPersistent(dataDir, 0)

node := engine.NewRaftNode(eng, raft.Config{
    ID:                 "node-0",
    Peers:              []string{"node-1", "node-2"},
    Transport:          myTransport, // 生产环境提供真实网络实现
    HeartbeatInterval:  50 * time.Millisecond,
    ElectionTimeoutMin: 150 * time.Millisecond,
})
node.Start()
defer node.Stop()
```

集成后：Raft 选出 leader → 该节点引擎 `Promote()` 变为可写；退为 follower →
`Demote()` 变为只读。客户端写请求发往非 leader 会被引擎拒绝
（`NotWritablePrimary`，错误码 10107），应重定向到 leader。

### 4.2 提交命令并等待多数派确认

```go
if ok, idx, _ := node.Propose(cmdBytes); ok {
    if node.WaitCommit(idx, 3*time.Second) {
        // 命令已被多数派提交，可安全应用
    }
}
```

### 4.3 自定义传输层

生产环境需实现 `raft.Transport` 接口（基于 TCP/gRPC 等），要求：目标不可达时返回
error 而非阻塞；并发安全。测试可直接用 `raft.NewMemoryNetwork()`。

内置的 `TCPTransport` 可直接用于真实多节点部署：

```go
peerAddrs := map[string]string{"n1": "10.0.0.2:9000", "n2": "10.0.0.3:9000"}
store, _ := raft.NewFileStorage(dataDir) // 持久状态落盘，支持崩溃恢复
node := raft.NewNode(raft.Config{
    ID: "n0", Peers: []string{"n1", "n2"}, Storage: store,
})
transport := raft.NewTCPTransport(":9000", peerAddrs, node)
_ = transport.Start()
defer transport.Stop()
node.Start()
defer node.Stop()
```

## 5. 故障场景行为

| 场景 | 行为 |
|------|------|
| leader 宕机/被隔离 | 多数派分区在选举超时后选出更高任期的新 leader |
| 少数派分区 | 无法凑齐多数派，不能提交新日志、不能产生更高任期 leader（安全性） |
| 多数派分区 | 正常选主并提交（活性） |
| 分区恢复 | 旧 leader 收到更高任期后自动降级，集群收敛到单一 leader |
| 陈旧 RPC 响应 | 通过任期校验丢弃，不污染新任期状态 |

## 6. 测试

- 单元测试 `internal/raft/node_test.go`：确定性验证 RPC 规则（任期比较、每任期一票、
  日志新旧比较、一致性检查、日志覆盖、提交推进）。
- 集成测试 `internal/raft/cluster_test.go`：多节点选举、leader 故障重选、少数派不可
  提交、多数派提交、分区恢复收敛。
- 引擎集成测试 `internal/engine/raft_integration_test.go`：Raft 角色变化正确驱动引擎
  读写权限切换。

运行：

```bash
go test ./internal/raft/ -race -cover
go test ./internal/engine/ -run Raft -race
```

## 7. 简化与边界

当前实现已覆盖选主、多数派仲裁、持久状态崩溃恢复与真实 TCP 跨节点通信。为保持范围
可控，以下为已知简化（不影响选主与仲裁语义的正确性）：

- 持久状态以 JSON 全量落盘（`FileStorage`），适合中小规模日志；超大日志可后续改为
  分段追加 + 快照；
- 未实现日志快照/压缩（log compaction）与集群成员动态变更（joint consensus）；
- `TCPTransport` 使用短连接 + JSON 编码，注重可读性与正确性；对超高吞吐场景可后续
  引入连接池与二进制编码。

这些均为清晰的后续增强方向。
