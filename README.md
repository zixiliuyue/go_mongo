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

- **MongoDB 查询语法兼容**：支持 `$eq / $ne / $gt / $gte / $lt / $lte / $in / $nin / $and / $or / $nor / $not / $exists / $regex / $size / $all / $mod / $type / $elemMatch` 等操作符，支持点号嵌套路径与数组字段匹配。
- **日志结构磁盘存储引擎**：类 Bitcask 设计，追加写 + 内存 keydir 索引，支持数据文件滚动、CRC 完整性校验、墓碑删除与空间压缩（compaction）。
- **预写日志（WAL）与崩溃恢复**：可选启用（`enable_wal`），写路径先写 WAL（CRC + LSN），进程崩溃重启后先重放数据文件再补齐 WAL 记录，实现“已写 WAL 即不丢失”；数据落盘后 checkpoint 截断 WAL。配合 `writeConcern: {j: true}` 提供“确认即已落盘”的 journaling 语义。
- **MongoDB 线路协议**：实现 `OP_MSG`（2013）与 `OP_QUERY`/`OP_REPLY` 握手路径，兼容现代 MongoDB 驱动与 `mongosh`。
- **完整 CRUD**：`insert / find / update / delete / count`，更新支持 `$set / $unset / $inc / $mul / $min / $max / $rename / $push / $pull / $pop / $addToSet` 及整体替换。
- **SCRAM-SHA-256 认证与命令级鉴权（RBAC）**：`createUser / updateUser / dropUser / usersInfo` 用户管理与 `saslStart / saslContinue` 完整挑战-响应握手（RFC 5802/7677）；仅存 salt/迭代次数/StoredKey/ServerKey，支持互相认证、会话令牌与强口令策略。可选启用命令级鉴权（`auth_enable`），认证用户按角色（read/readWrite/dbAdmin/userAdmin/dbOwner/root）判定命令权限。
- **查询计划解释（explain）**：`explain` 命令报告查询走全表扫描（COLLSCAN）还是命中二级索引（IXSCAN），并给出 `nReturned / totalKeysExamined / totalDocsExamined` 执行统计，便于验证索引命中与调优。
- **复合写语义**：`findAndModify`（原子查找并修改/删除，支持 query/sort/update/new/upsert/fields/remove）与 `bulkWrite`（六种操作、有序/无序、部分失败汇总），在引擎级写锁下保证复合操作原子性。
- **查询增强**：`find` 支持多级排序（`sort`）、分页（`skip` / `limit`）与字段投影（`projection`，含点号嵌套路径）。
- **游标分页**：`find` / `aggregate` 按 `batchSize` 分批，返回非零 `cursor.id`，配合 `getMore` / `killCursors` 分批拉取与释放。
- **聚合管道**：`aggregate` 支持 `$match / $project / $addFields / $set / $sort / $skip / $limit / $count / $group / $unwind / $lookup / $bucket / $facet / $graphLookup`；`$project`/`$addFields` 支持表达式（算术/字符串/比较/逻辑/`$cond`/`$ifNull`/`$size` 等），`$lookup` 采用哈希关联做同库等值连接，`$graphLookup` 支持同库递归关联（含 `maxDepth`），分组累加器覆盖 `$sum / $avg / $min / $max / $first / $last / $push`；`$sort` 在超阈值时自动启用**外部归并排序溢写**（临时文件 k 路归并），避免大结果集撑爆内存。
- **运维与元数据命令**：`listDatabases / listCollections / dbStats / collStats / serverStatus / create / drop`，便于 mongosh/Compass 浏览结构与查看运行指标。
- **TTL 自动过期**：单字段时间索引可声明 `expireAfterSeconds`，后台回收器周期性删除过期文档，适合会话/缓存/临时数据场景。
- **二级索引**：`createIndexes / listIndexes / dropIndexes`，为查询建立内存倒排索引，将命中查询从全表扫描 O(n) 降为按主键定位；支持单字段与复合索引，**单字段索引额外支持范围查询命中**（`$gt / $gte / $lt / $lte`），写入时自动维护，索引目录持久化后进程重启自动恢复。
- **TLS 加密传输**：支持 TLS 1.2+ 加密连接，保证传输数据全程加密（可选启用）。
- **企业级工程规范**：统一错误码体系、结构化日志、原子指标监控（含 P50/P90/P99 延迟分位数）、YAML + 环境变量配置、并发安全设计、依赖倒置的接口化架构。
- **完善的工程化配套**：golangci-lint 静态检查、GitHub Actions CI/CD、多阶段 Dockerfile、pre-commit 钩子。
- **高测试覆盖率**：内部包整体测试覆盖率 **89%+**，含并发安全测试、TLS 端到端测试、协议往返测试与端到端 TCP 集成测试。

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

**查询增强能力**：

- 排序：`db.coll.find(...).sort({ age: -1, name: 1 })`（多级排序键）
- 分页：`.skip(N)`、`.limit(N)`，或结合 `batchSize` + 游标 `getMore` 分批拉取
- 投影：`db.coll.find({}, { name: 1, _id: 0 })`（包含/排除式，支持嵌套路径）
- 聚合：`db.coll.aggregate([{ $match: ... }, { $group: { _id: "$cat", total: { $sum: "$qty" } } }])`
- 索引：`db.coll.createIndex({ city: 1 })` 加速等值查询；`db.coll.getIndexes()` / `dropIndex(...)`

---

## 配置说明

配置优先级（从低到高）：**内置默认值 → YAML 文件 → 环境变量**。

`configs/config.yaml`：

```yaml
server:
  host: 127.0.0.1
  port: 27017
  max_connections: 1000
  # tls_enable: false    # 可选：启用 TLS 加密传输
  # tls_cert_file: ""    # TLS 证书路径（PEM 格式）
  # tls_key_file: ""     # TLS 私钥路径（PEM 格式）
  # auth_enable: false   # 可选：启用命令级鉴权（RBAC）
storage:
  data_dir: ./data
  max_datafile_mb: 128
  sync_on_write: false
  enable_wal: false      # 可选：启用预写日志（WAL）与崩溃恢复
log:
  level: info
  format: text
```

支持的环境变量（覆盖同名配置）：

| 环境变量 | 对应配置 |
|----------|----------|
| `GODB_SERVER_HOST` | `server.host` |
| `GODB_SERVER_PORT` | `server.port` |
| `GODB_SERVER_TLS_ENABLE` | `server.tls_enable` |
| `GODB_SERVER_TLS_CERT_FILE` | `server.tls_cert_file` |
| `GODB_SERVER_TLS_KEY_FILE` | `server.tls_key_file` |
| `GODB_SERVER_AUTH_ENABLE` | `server.auth_enable` |
| `GODB_STORAGE_DATA_DIR` | `storage.data_dir` |
| `GODB_STORAGE_SYNC_ON_WRITE` | `storage.sync_on_write` |
| `GODB_STORAGE_ENABLE_WAL` | `storage.enable_wal` |
| `GODB_LOG_LEVEL` | `log.level` |
| `GODB_LOG_FORMAT` | `log.format` |

---

## 构建与开发

项目提供了完整的 Makefile 目标：

```bash
make build      # 编译，产物输出到 bin/
make test       # 运行全部单元测试并统计覆盖率
make test-race  # 竞态检测测试（需 CGO_ENABLED=1）
make cover      # 生成 HTML 覆盖率报告 coverage.html
make lint       # golangci-lint 全面静态检查
make vet        # 仅运行 go vet
make fmt        # gofmt -s 格式化全部源码
make bench      # 运行基准测试
make run        # 编译并以默认配置启动服务器
make clean      # 清理构建产物、覆盖率文件与数据目录
make docker-build # 构建 Docker 镜像
make docker-run   # 构建并运行 Docker 容器
make help       # 查看全部目标
```

> Windows 用户若无 `make`，可直接使用对应的 `go` 命令；`golangci-lint` 需先执行 `go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest`。

---

## Docker 部署

godb 提供了多阶段构建 Dockerfile，生成最小化运行镜像：

```bash
# 构建镜像
make docker-build

# 运行容器（映射 27017 端口，挂载数据目录）
make docker-run

# 或手动操作
docker build -t godb:latest .
docker run -d -p 27017:27017 -v $(pwd)/data:/data godb:latest
```

配置通过环境变量注入（如 `GODB_SERVER_PORT`、`GODB_STORAGE_DATA_DIR` 等），详见 [配置说明](#配置说明)。

---

## 文档

| 文档 | 说明 |
|------|------|
| [API 文档](docs/API.md) | 完整命令参考、查询/更新操作符、错误码、驱动连接示例 |
| [部署运维指南](docs/DEPLOYMENT.md) | 环境要求、Docker 部署、TLS 配置、监控指标、运维最佳实践 |
| [开发者指南](docs/DEVELOPMENT.md) | 架构设计、开发工作流、代码规范、测试指南、CI/CD 说明 |

---

## 测试与覆盖率

```bash
make test
```

各模块覆盖率（`go test -cover`）：

| 包 | 覆盖率 |
|----|--------|
| `internal/metrics` | 97.3% |
| `internal/logger` | 94.1% |
| `internal/errs` | 93.3% |
| `internal/config` | 92.5% |
| `internal/query` | 90.2% |
| `internal/server` | 88.4% |
| `internal/storage` | 88.2% |
| `internal/engine` | 87.9% |
| `internal/wire` | 85.4% |
| **整体** | **89.0%** |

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

### 复合写基准（findAndModify / bulkWrite）

复合写基准代码位于 [`internal/engine/crud_write_test.go`](internal/engine/crud_write_test.go) 与
[`internal/engine/crud_bulk_test.go`](internal/engine/crud_bulk_test.go)。在 `Apple M1 Pro`
上的实测结果（`sync_on_write=false`）：

| 基准 | 吞吐（ns/op） | 内存（B/op） | 分配次数（allocs/op） |
|------|--------------|-------------|----------------------|
| `FindAndModify`（1000 文档中定位并 $inc 1 条） | ~2,953,407 | 1,540,762 | 45,695 |
| `BulkWriteInsert`（单批 1000 条 insertOne，无序） | ~3,755,500 | 1,369,210 | 20,753 |
| `InsertOne`（对照） | ~3,893 | 1,028 | 19 |
| `UpdateOne`（对照） | ~6,710 | 2,283 | 51 |

- **findAndModify**：约 **2.95ms/op**，成本主要来自一次全集合扫描定位（无索引时 O(n)）；
  命中已建二级索引的等值查询可显著降低该开销。
- **bulkWrite**：单批 1000 条插入约 **3.76ms/op**，即每文档约 **3.8µs**，与单条 `InsertOne`
  基本持平——批量入口消除了每操作的命令解析与网络往返开销，是大批量写入的推荐路径。
- 对比官方 MongoDB：官方 `findAndModify` 借助 `_id`/二级索引通常在亚毫秒级完成定位，
  本实现的差距同样来自读取路径缺少索引；`bulkWrite` 的单机吞吐在架构上具备竞争力。

### 认证基准（SCRAM-SHA-256）

认证基准代码位于 [`internal/auth/bench_test.go`](internal/auth/bench_test.go)。在 `Apple M1 Pro`
上的实测结果：

| 基准 | 吞吐（ns/op） | 内存（B/op） | 分配次数（allocs/op） |
|------|--------------|-------------|----------------------|
| `SaltedPassword`（15000 次 PBKDF2） | ~1,769,908 | 788 | 11 |
| `NewCredential`（建用户，含盐+PBKDF2） | ~1,772,429 | 2,208 | 34 |
| `FullHandshake`（服务端 Step1+Step2） | ~1,772,889 | 6,981 | 102 |

- 单次认证约 **1.77ms**，成本几乎全部来自 PBKDF2 的 15000 次迭代——这是**有意的安全成本**，
  用于抬高离线爆破难度。迭代次数可按安全/延迟权衡调整（下限 4096）。
- 对比官方 MongoDB：官方 SCRAM-SHA-256 默认迭代次数为 15000，与本实现一致，单次认证延迟量级相当；
  认证属于低频操作，1~2ms 的开销对整体吞吐影响可忽略。

---

## 已知限制

本项目聚焦于查询语法兼容、存储引擎与协议实现，以下为有意识的取舍：

- **二级索引仅支持内存态**：索引目录（名称与字段定义）持久化到底层存储，**进程重启后自动恢复**；倒排桶由文档派生，重启时通过回填重建。等值查询（字面量或 `{$eq: v}`）命中单/复合索引；**单字段索引额外维护有序条目列表**，支持范围查询（`$gt/$gte/$lt/$lte`，O(log n) 定位）、`$in` 多值命中，以及 `sort` 免排序（按索引顺序输出）；候选集仍由 matcher 复核。复合索引的范围前缀命中暂未实现，此类查询回退全表扫描。
- **聚合管道为内存执行**：`aggregate` 逐阶段处理，`$sort` 超阈值时启用外部归并排序溢写（临时文件）以控制内存；已支持 `$addFields`/`$set`/`$bucket`/`$facet`/`$graphLookup`，`$lookup`/`$graphLookup` 仅支持同库关联（不支持 `pipeline`/`let` 子管道形式），其余阶段（如 `$replaceRoot`）暂未实现。
- **游标为快照语义**：`find` / `aggregate` 在查询时一次性取全量结果并按 `batchSize` 分批，游标带空闲过期回收；大结果集会占用与结果规模成正比的内存。
- **认证已实现、鉴权可选可关闭**：支持 SCRAM-SHA-256 认证与用户管理，`roles` 已持久化；
  命令级鉴权（RBAC）通过 `auth_enable: true` 启用，默认关闭以保持兼容性。
  SCRAM 用户口令的规范化用原始 UTF-8 近似 SASLprep（零外部依赖取舍），channel binding 仅支持 `n`/`y`（不使用真实 CB）。
- **`InsertMany` 非原子**：失败时已插入的文档不回滚。
- **复合写无跨操作事务**：`bulkWrite` 遇错不回滚已完成操作（有序模式停在错误处、无序模式汇总错误）；`writeConcern: {j: true}` 已支持——启用 WAL 时确认前强制刷盘（journaling 语义），未启用 WAL 时退化为数据文件刷盘。
- **压缩（compaction）为全量阻塞式**：适合低峰期后台触发，未做增量分级压缩。

---

## 目录结构

```
go_mongo/
├── cmd/server/            # 可执行入口：配置加载、服务启动、优雅关闭
├── configs/               # 默认 YAML 配置
├── docs/                  # 文档：API 参考、部署指南、开发者指南
├── .github/workflows/     # CI/CD 流水线配置
├── internal/
│   ├── config/            # 配置管理（YAML + 环境变量）
│   ├── engine/            # 数据库引擎层：集合、CRUD、基准测试
│   ├── errs/              # 统一错误类型与错误码
│   ├── logger/            # 结构化日志（基于 log/slog）
│   ├── metrics/           # 原子性能指标收集（含 P50/P90/P99 分位数）
│   ├── query/             # 查询匹配引擎：编译、比较、操作符
│   ├── server/            # 网络服务、命令分发、TLS 加密、握手
│   ├── storage/           # 日志结构磁盘存储引擎
│   └── wire/              # MongoDB 线路协议编解码
├── Dockerfile             # 多阶段 Docker 构建
├── Makefile
├── go.mod
└── README.md
```
