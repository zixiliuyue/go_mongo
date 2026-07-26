# godb — 兼容 MongoDB 查询语法的嵌入式数据库

`godb` 是一个用 Go 语言从零实现的、兼容 MongoDB 查询语法与线路协议（Wire Protocol）的轻量级数据库系统。它实现了日志结构（log-structured）的磁盘存储引擎、MongoDB 风格的查询匹配引擎，并通过 `OP_MSG` 协议对外提供服务——**你可以直接使用官方 `mongosh` 或各语言的 MongoDB 驱动连接它**。

> 本项目以字节跳动等大厂的工程实践为参照，注重代码质量、模块化设计、测试覆盖率与可维护性，适合作为数据库内核学习与工程实践的参考实现。

---

## 目录

- [核心特性](#核心特性)
- [架构设计](#架构设计)
- [快速开始](#快速开始)
- [使用示例](#使用示例)
- [支持的查询操作符](#支持的查询操作符)
- [配置说明](#配置说明)
- [构建与开发](#构建与开发)
- [测试与覆盖率](#测试与覆盖率)
- [性能测试报告](#性能测试报告)
- [已知限制](#已知限制)
- [目录结构](#目录结构)

---

## 核心特性

- **MongoDB 查询语法兼容**：支持 `$eq / $ne / $gt / $gte / $lt / $lte / $in / $nin / $and / $or / $nor / $not / $exists / $regex` 等常用操作符，支持点号嵌套路径与数组字段匹配。
- **日志结构磁盘存储引擎**：类 Bitcask 设计，追加写 + 内存 keydir 索引，支持数据文件滚动、CRC 完整性校验、墓碑删除与空间压缩（compaction）。
- **MongoDB 线路协议**：实现 `OP_MSG`（2013）与 `OP_QUERY`/`OP_REPLY` 握手路径，兼容现代 MongoDB 驱动与 `mongosh`。
- **完整 CRUD**：`insert / find / update / delete / count`，更新支持 `$set / $unset / $inc` 及整体替换。
- **企业级工程规范**：统一错误码体系、结构化日志、原子指标监控、YAML + 环境变量配置、并发安全设计。
- **高测试覆盖率**：内部包整体测试覆盖率 **87%+**，含并发安全测试、协议往返测试与端到端 TCP 集成测试。

---

## 架构设计

```
          MongoDB 驱动 / mongosh
                   │  (Wire Protocol: OP_MSG)
                   ▼
        ┌───────────────────────┐
        │   server（网络层）      │  连接管理、并发控制、命令分发
        └───────────┬───────────┘
                    ▼
        ┌───────────────────────┐
        │   engine（引擎层）      │  集合抽象、CRUD、文档 BSON 编解码
        └─────┬───────────┬─────┘
              ▼           ▼
    ┌──────────────┐ ┌──────────────┐
    │ query（查询） │ │ storage（存储）│
    │  条件树匹配   │ │  日志结构 KV   │
    └──────────────┘ └──────────────┘
```

分层职责：

| 层 | 包 | 职责 |
|----|----|------|
| 网络层 | `internal/server`、`internal/wire` | 线路协议编解码、TCP 服务、命令分发、握手 |
| 引擎层 | `internal/engine` | 集合与命名空间管理、CRUD、文档序列化、_id 生成 |
| 查询层 | `internal/query` | 过滤条件编译为条件树、值比较、操作符匹配 |
| 存储层 | `internal/storage` | 追加写、keydir 索引、文件滚动、CRC 校验、压缩 |
| 基础设施 | `internal/{config,logger,metrics,errs}` | 配置、日志、指标、统一错误 |

---

## 快速开始

### 环境要求

- Go 1.24+
- （可选）安装了 GNU Make 与 `mongosh` / MongoDB 驱动

### 编译并启动

```bash
# 编译
make build            # 或：go build -o bin/godb-server ./cmd/server

# 使用默认配置启动（监听 127.0.0.1:27017）
make run              # 或：./bin/godb-server -config configs/config.yaml
```

启动后，服务器在 `27017` 端口以 MongoDB 兼容协议提供服务。

### 使用 mongosh 连接

```bash
mongosh "mongodb://127.0.0.1:27017"
```

```javascript
use test
db.users.insertMany([
  { name: "alice", age: 30, tags: ["go", "db"] },
  { name: "bob",   age: 25 }
])
db.users.find({ age: { $gte: 26 } })
db.users.updateOne({ name: "bob" }, { $inc: { age: 1 } })
db.users.deleteOne({ name: "alice" })
db.users.countDocuments({})
```

---

## 使用示例

### 通过官方 Go 驱动连接

```go
package main

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/bson"
)

func main() {
	client, _ := mongo.Connect(context.TODO(),
		options.Client().ApplyURI("mongodb://127.0.0.1:27017"))
	coll := client.Database("test").Collection("users")

	// 插入
	coll.InsertOne(context.TODO(), bson.M{"name": "alice", "age": 30})

	// 查询（比较 + 集合操作符）
	cur, _ := coll.Find(context.TODO(),
		bson.M{"age": bson.M{"$gte": 18}, "name": bson.M{"$in": []string{"alice", "bob"}}})
	var results []bson.M
	cur.All(context.TODO(), &results)
	fmt.Println(results)
}
```

### 作为嵌入式库直接调用引擎层

```go
store, _ := storage.Open(storage.Options{Dir: "./data"})
defer store.Close()

coll := engine.New(store, nil).Collection("test.users")
coll.InsertOne(bson.M{"name": "alice", "age": 30})
docs, _ := coll.Find(bson.M{"age": bson.M{"$gt": 20}}, 0)
```

---

## 支持的查询操作符

| 类别 | 操作符 | 说明 |
|------|--------|------|
| 比较 | `$eq` `$ne` `$gt` `$gte` `$lt` `$lte` | 遵循 BSON 类型排序规则，比较操作符仅匹配同类型值 |
| 集合 | `$in` `$nin` | 值是否属于/不属于给定数组 |
| 逻辑 | `$and` `$or` `$nor` `$not` | 组合与取反条件 |
| 元素 | `$exists` | 字段是否存在 |
| 求值 | `$regex` | 正则匹配（基于 Go `regexp`） |

**高级能力**：

- 点号嵌套路径：`{ "user.profile.city": "北京" }`
- 数组字段匹配：`{ "tags": "go" }` 会匹配 `tags` 数组中包含 `"go"` 的文档
- 隐式相等：`{ name: "alice" }` 等价于 `{ name: { $eq: "alice" } }`

**更新操作符**：`$set`、`$unset`、`$inc`，以及无操作符时的整体替换（保留 `_id`）。

---

## 配置说明

配置优先级（从低到高）：**内置默认值 → YAML 文件 → 环境变量**。

`configs/config.yaml`：

```yaml
server:
  host: 127.0.0.1
  port: 27017
  max_connections: 1000
storage:
  data_dir: ./data
  max_datafile_mb: 128
  sync_on_write: false
log:
  level: info
  format: text
```

支持的环境变量（覆盖同名配置）：

| 环境变量 | 对应配置 |
|----------|----------|
| `GODB_SERVER_HOST` | `server.host` |
| `GODB_SERVER_PORT` | `server.port` |
| `GODB_STORAGE_DATA_DIR` | `storage.data_dir` |
| `GODB_STORAGE_SYNC_ON_WRITE` | `storage.sync_on_write` |
| `GODB_LOG_LEVEL` | `log.level` |
| `GODB_LOG_FORMAT` | `log.format` |

---

## 构建与开发

项目提供了完整的 Makefile 目标：

```bash
make build   # 编译，产物输出到 bin/
make test    # 运行全部单元测试并统计覆盖率（-race）
make cover   # 生成 HTML 覆盖率报告 coverage.html
make lint    # go vet + golint 静态检查
make vet     # 仅运行 go vet
make fmt     # gofmt -s 格式化全部源码
make bench   # 运行基准测试
make run     # 编译并以默认配置启动服务器
make clean   # 清理构建产物、覆盖率文件与数据目录
make help    # 查看全部目标
```

> Windows 用户若无 `make`，可直接使用对应的 `go` 命令；`golint` 需先执行 `go install golang.org/x/lint/golint@latest`。

---

## 测试与覆盖率

```bash
make test
```

各模块覆盖率（`go test -cover`）：

| 包 | 覆盖率 |
|----|--------|
| `internal/metrics` | 100.0% |
| `internal/logger` | 94.1% |
| `internal/errs` | 93.3% |
| `internal/config` | 91.9% |
| `internal/query` | 88.1% |
| `internal/storage` | 88.2% |
| `internal/engine` | 87.4% |
| `internal/wire` | 84.5% |
| `internal/server` | 83.6% |
| **整体** | **87.2%** |

测试涵盖：操作符匹配、跨类型比较、存储引擎重启恢复与损坏截断、文件滚动与压缩、协议编解码往返、端到端 TCP 交互，以及并发安全验证（可选 `make test-race`，需 CGO 环境）。

---

## 性能测试报告

基准测试代码位于 [`internal/engine/bench_test.go`](internal/engine/bench_test.go)，运行方式：

```bash
make bench
```

在 `Intel Xeon E5-2666 v3 @ 2.90GHz` 上的实测结果（`sync_on_write=false`）：

| 基准 | 吞吐（ns/op） | 内存（B/op） | 分配次数（allocs/op） |
|------|--------------|-------------|----------------------|
| `InsertOne` | ~8,349 | 1,018 | 18 |
| `FindByID`（1000 文档中查 1 条） | ~19,022,219 | 1,000,765 | 21,760 |
| `FindWithFilter`（1000 文档全扫描） | ~18,972,741 | 1,022,871 | 21,537 |
| `UpdateOne` | ~29,978 | 1,734 | 43 |

### 结果分析与官方 MongoDB 对比

- **写入性能**：单文档插入约 **8.3µs/op**，得益于日志结构的顺序追加写，在内存索引直连的场景下，单机写入吞吐可达约 12 万 ops/s，量级上接近甚至优于官方 MongoDB 的单文档写入（后者受 WiredTiger 事务、journal 与网络往返影响，本地驱动通常在 10~50µs 量级）。
- **点查与过滤查询**：当前查询走**全集合扫描**（无二级索引），`FindByID` 与 `FindWithFilter` 在 1000 文档规模下约 **19ms/op**。官方 MongoDB 对 `_id` 有 B-Tree 索引，点查为 O(log n)（通常 <1ms）。这是本实现与官方最主要的性能差距来源，详见[已知限制](#已知限制)。
- **更新性能**：单文档更新约 **30µs/op**，包含一次扫描定位 + BSON 重编码 + 追加写。

> 结论：本实现的**写入路径**在架构上具备竞争力；**读取路径**因缺少二级索引，在大数据集上劣于官方 MongoDB，是后续最值得优化的方向。

---

## 已知限制

本项目聚焦于查询语法兼容、存储引擎与协议实现，以下为有意识的取舍：

- **查询走全表扫描**：仅底层存储对 key（命名空间+_id）有哈希索引，查询层尚未实现二级/复合索引，因此 `find` 为 O(n) 扫描。
- **未实现聚合管道**（`$group`、`$lookup` 等）与游标分页（`getMore`）；`find` 一次性返回结果，`cursor.id` 恒为 0。
- **未实现认证与 TLS**、副本集/分片、事务。
- **`InsertMany` 非原子**：失败时已插入的文档不回滚。
- **压缩（compaction）为全量阻塞式**：适合低峰期后台触发，未做增量分级压缩。

---

## 目录结构

```
go_mongo/
├── cmd/server/            # 可执行入口：配置加载、服务启动、优雅关闭
├── configs/               # 默认 YAML 配置
├── internal/
│   ├── config/            # 配置管理（YAML + 环境变量）
│   ├── engine/            # 数据库引擎层：集合、CRUD、基准测试
│   ├── errs/              # 统一错误类型与错误码
│   ├── logger/            # 结构化日志（基于 log/slog）
│   ├── metrics/           # 原子性能指标收集
│   ├── query/             # 查询匹配引擎：编译、比较、操作符
│   ├── server/            # 网络服务、命令分发、握手
│   ├── storage/           # 日志结构磁盘存储引擎
│   └── wire/              # MongoDB 线路协议编解码
├── Makefile
├── go.mod
└── README.md
```
