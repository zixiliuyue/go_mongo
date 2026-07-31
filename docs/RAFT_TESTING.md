# Raft 包测试方法论与用例说明

本文件说明 `internal/raft` 包的测试方案：所用框架、测试分层、用例设计原理、
关键技术手段（注入点 seam）与每类测试的预期结果。该包已达成 **100% 语句覆盖**
（`go test ./internal/raft/ -cover` 输出 `coverage: 100.0% of statements`），
并通过 `-race` 竞态检测。

## 1. 测试框架

- **框架**：Go 标准库 `testing`（无第三方依赖）。
- **覆盖率工具**：`go test -coverprofile` + `go tool cover -func/-html`。
- **竞态检测**：`go test -race`（覆盖并发选举/心跳/复制路径）。

选用标准库的原因：Raft 逻辑重在状态机与并发时序，标准 `testing` 配合确定性桩
（stub）与注入点（seam）即可精确控制，无需引入 mock 框架，保持依赖精简。

## 2. 测试分层与文件组织

| 测试文件 | 层次 | 覆盖对象 |
|----------|------|----------|
| `node_test.go` | 单元（确定性） | RPC 规则：任期比较、每任期一票、日志新旧比较、一致性检查、日志覆盖、提交推进 |
| `storage_test.go` | 单元 + 恢复 | 内存/文件存储读写、节点重启恢复、崩溃后不二次投票 |
| `cluster_test.go` | 集成 | 内存网络多节点：选举、故障重选、少数派不可提交、多数派提交、分区恢复收敛 |
| `transport_tcp_test.go` | 集成 | 真实 TCP：选主、多数派提交、不可达错误、启停幂等 |
| `coverage_test.go` | 单元（补充分支） | 纯函数、只读访问器、生命周期、选举/心跳的降级与回退分支 |
| `errorpath_test.go` | 单元（错误注入） | 存储写盘/序列化失败、TCP 监听/拨号/编解码失败 |
| `transport_tcp_errors_test.go` | 单元（错误注入） | serve 临时错误 continue、handleConn 反序列化失败、Send* 各错误分支 |

## 3. 用例设计原理

测试用例按"路径类型"系统性设计，确保标准、边界、错误三类场景全覆盖：

### 3.1 标准路径（happy path）
验证协议在无故障时的正确行为。例如：
- `TestClusterElectsSingleLeader`：集群启动 → 选出唯一 leader（预期：`LeaderCount()==1`）；
- `TestMajorityCommit`：leader 提案 → 多数派复制 → 提交（预期：`WaitCommit` 返回 true）。

### 3.2 边界路径（edge cases）
验证极端但合法的输入与状态转换。例如：
- `TestMajorityCalc`：1/3/5 节点集群的多数派分别为 1/2/3；
- `TestRequestVoteOnePerTerm`：同任期第二个候选人被拒（预期：`VoteGranted==false`）；
- `TestAppendEntriesConsistencyCheckFails` / `...OverwritesConflict`：日志不匹配时截断/覆盖；
- `TestWaitCommitTimeout`：未提交时超时返回 false，已满足时立即返回 true。

### 3.3 错误路径（error scenarios）
验证故障与异常输入下的错误传播与安全性。例如：
- `TestNoDoubleVoteAfterRestart`：崩溃重启后同任期不二次投票（**选举安全性**关键用例）；
- `TestMinorityPartitionCannotCommit`：少数派分区无法提交（**多数派仲裁安全性**）；
- 存储类：`TestSaveWriteError`/`TestSaveSyncError`/`TestSaveRenameError`/`TestLoadUnmarshalError` 等；
- 传输类：`TestTCPStartListenError`/`TestTCPSendDialError`/`TestSendReplyUnmarshalError` 等。

## 4. 关键技术手段：注入点（seam）

部分错误分支（磁盘 `fsync`/`rename` 失败、`net.Listen`/`net.DialTimeout` 失败、
JSON 编解码失败）在正常测试环境几乎不可自然复现。为在**不牺牲生产代码正确性**的
前提下覆盖它们，引入了最小化的包级函数变量作为注入点：

- `storage.go`：`osMkdirAll`/`osRename`/`osReadFile`/`jsonMarshalState`/`openTempFileFn`；
- `transport_tcp.go`：`netListen`/`netDialTimeout`。

生产环境这些变量指向标准库实现，行为与原先完全一致；测试中临时替换为"返回错误的
桩"，并通过 `defer` 恢复，从而确定性地触发错误处理逻辑。这是 Go 社区广泛采用的
可测性模式，避免了为单元测试引入重型依赖注入框架。

此外还使用了两类桩：
- `stubTransport`：可编程的 `Transport`，用于让单个节点在无真实网络时触发
  "投票收到更高任期→降级""AppendEntries 失败→nextIndex 回退"等内部分支；
- 自定义 `net.Listener`/`net.Conn` 桩（`transientListener`/`errConn`）：触发
  serve 的临时 Accept 错误重试、客户端请求编码失败等分支。

## 5. 并发与时序处理

Raft 高度依赖时序，测试通过以下方式保证稳定性（避免 flaky）：
- 集成测试使用 `waitFor(timeout, cond)` 轮询等待收敛，而非固定 `sleep`；
- 计时参数在测试中调小（心跳 20–30ms、选举超时 60–100ms）以加速收敛；
- 所有并发路径均在 `-race` 下验证无数据竞争。

## 6. 预期结果与验收标准

| 验收项 | 命令 | 预期输出 |
|--------|------|----------|
| 全部通过 | `go test ./internal/raft/ -count=1` | `ok`（无 FAIL） |
| 100% 覆盖 | `go test ./internal/raft/ -cover` | `coverage: 100.0% of statements` |
| 无数据竞争 | `go test -race ./internal/raft/` | `ok`（无 DATA RACE 报告） |
| 逐函数核对 | `go tool cover -func=<profile>` | 每个函数均为 `100.0%` |

## 7. 复现方式

```bash
# 运行全部测试 + 覆盖率
go test ./internal/raft/ -count=1 -coverprofile=/tmp/raft.out
go tool cover -func=/tmp/raft.out | tail -1     # 预期 total: 100.0%

# 竞态检测
go test -race ./internal/raft/ -count=1

# 可视化未覆盖行（应全绿）
go tool cover -html=/tmp/raft.out
```
