# oplog 持久化设计（v2 存储格式）

本文件说明 godb 内存环形 oplog 的磁盘持久化机制（v2），涵盖存储格式、索引、恢复
流程、fsync 策略与性能/可靠性权衡。实现见
[internal/engine/oplog_store_v2.go](../internal/engine/oplog_store_v2.go)。

## 1. 背景与目标

内存环形 oplog 为变更流（Change Streams）与主从复制提供事件源，但容量有限且进程
退出即失。v2 持久化在其之上落盘，达成：

- **正常重启恢复**：重放磁盘文件重建内存环形缓冲、稀疏索引与 nextTime，变更流/复制
  从断点继续；
- **崩溃回溯与一致性**：通过双 CRC + 记录魔数检测半写/位翻转，遇损坏截断到最后一条
  可信记录，保证恢复后状态一致；
- **性能/可靠性平衡**：可配置 fsync 策略，落盘不显著拖慢吞吐；
- **中等规模适配**：稀疏索引使断点续读接近 O(log N)，避免每次全量扫描。

## 2. 存储布局

```
+----------------------------+
| 文件头 File Header (32B)   |
+----------------------------+
| 记录 Record 1              |
| 记录 Record 2              |
| ...                        |
+----------------------------+
```

### 2.1 文件头（32 字节，小端序）

| 字段 | 大小 | 说明 |
|------|------|------|
| magic | 4 | `"OPL2"`，识别格式并与 v1（无头）区分 |
| version | 2 | 格式版本（当前 2） |
| reserved | 2 | 预留 |
| baseOpTime | 8 | 文件首条记录的 opTime（快速判断覆盖范围） |
| createUnixNano | 8 | 创建时间 |
| headerCRC | 4 | 覆盖前 24 字节的 CRC32 |
| pad | 4 | 对齐填充 |

### 2.2 记录格式（自描述，小端序）

| 字段 | 大小 | 说明 |
|------|------|------|
| recMagic | 4 | `"OREC"`，**数据冗余**，损坏后可重新对齐识别边界 |
| opTime | 8 | 记录自带操作序号，**支撑索引与断点定位**（无需解码 payload） |
| payloadLen | 4 | payload 字节数 |
| headerCRC | 4 | 覆盖 recMagic+opTime+payloadLen 的 CRC32 |
| payload | 变长 | 单条 OplogEntry 的 BSON 编码 |
| payloadCRC | 4 | 覆盖 payload 的 CRC32（**双重校验**） |

## 3. 索引机制（稀疏索引 + 断点定位）

内存维护稀疏索引：每 `indexInterval`（默认 64）条记录记一个锚点 `{opTime, offset}`。
`readSince(after)` 先对锚点二分，定位到最后一个 `opTime <= after` 的偏移，从该处顺读
并解码。相比每次全量扫描（O(N)），断点续读降为 O(log N + 命中区间)，适配中等规模数据。

## 4. 恢复流程

1. 校验文件头魔数/版本/头部 CRC；空文件写入全新头；头损坏则重置为空；
2. 从头顺扫记录，逐条校验：记录魔数 → 头 CRC → payload CRC → BSON 解码；
3. 任一步失败视为尾部损坏，在该点**截断**文件（丢弃其后不可信数据），保证一致性；
4. 重建稀疏索引、baseOpTime、lastOpTime 与写偏移。

## 5. fsync 策略（性能/可靠性平衡）

| 策略 | 行为 | 适用 |
|------|------|------|
| `syncAlways` | 每次写入后立即 fsync | 最高可靠性，吞吐最低 |
| `syncInterval`（默认） | 后台协程定时刷盘（默认 200ms） | 兼顾吞吐；丢失窗口 ≤ 一个周期 |
| `syncNone` | 不主动 fsync，交由 OS | 最快，可靠性最低 |

默认 `syncInterval` 使高频写入不被每次 fsync 拖慢，同时将崩溃丢失窗口限制在一个刷盘
周期内，是吞吐与可靠性的折中。

## 6. 使用方式

```go
eng := engine.New(store, m)
// 启用 v2 持久化 oplog（默认后台定时刷盘）
if err := eng.EnableOplogPersistent(dataDir, 4096); err != nil { ... }
defer eng.CloseOplog()
```

文件写入 `dataDir/oplog.v2.log`。变更流/复制通过 `OplogSince(after)` 增量拉取，
断点续读在超出内存窗口时自动回退磁盘并借助稀疏索引定位。

## 7. 测试

单元测试见 [oplog_store_v2_test.go](../internal/engine/oplog_store_v2_test.go)，覆盖：

- 记录/文件头编解码与格式常量；
- 重启恢复（重放 + nextTime 续接 + 索引重建）与 capacity 裁剪；
- 稀疏索引断点定位与 readSince 边界；
- 崩溃场景：尾部半写、payload 位翻转、记录魔数破坏、文件头损坏/版本不匹配的截断/重置；
- 三种 fsync 策略行为与后台刷盘；关闭幂等；引擎端到端重启恢复。

运行：

```bash
go test ./internal/engine/ -run V2 -race -count=1
```

## 8. 兼容性与边界

- v1 格式（`oplog.log`，单文件追加 + 单 CRC）保留为遗留后端，`EnableOplogPersistent`
  现默认使用 v2（`oplog.v2.log`）；两者文件名不同，互不干扰。
- v2 恢复时一次性载入文件解析，适配中等规模；超大规模可后续扩展为分段文件 + 磁盘常驻
  索引 + 快照压缩。
