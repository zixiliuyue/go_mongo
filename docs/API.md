# API 文档

## 概述

godb 是一款兼容 MongoDB Wire Protocol 的嵌入式数据库。客户端可通过标准 MongoDB 驱动（Go 驱动、mongosh 等）与 godb 通信，无需任何特殊适配。

- **线路协议版本**：支持 OP_MSG（Wire Protocol 17）和 OP_QUERY（旧版握手）
- **数据格式**：BSON（Binary JSON）
- **默认端口**：27017
- **认证**：支持 SCRAM-SHA-256 认证与命令级鉴权（RBAC），默认关闭（`auth_enable: false`），仅内网/开发环境可免认证使用

---

## 支持的命令

godb 支持以下命令，通过 dispatch 表按命令名路由到对应处理器：

| 命令 | 描述 | 参考实现 |
|------|------|----------|
| `hello` / `isMaster` | 握手/能力协商 | `handshake.go` |
| `ping` | 健康检查 | `dispatch.go` |
| `buildInfo` | 服务器版本信息 | `handshake.go` |
| `insert` | 插入文档 | `handlers.go` |
| `find` | 查询文档（支持 sort/skip/limit/projection/batchSize） | `handlers.go` |
| `getMore` | 按游标分批拉取后续结果 | `handlers.go` |
| `killCursors` | 释放服务端游标 | `handlers.go` |
| `update` | 更新文档 | `handlers.go` |
| `delete` | 删除文档 | `handlers.go` |
| `count` | 统计文档数量 | `handlers.go` |
| `findAndModify` | 原子查找并修改/删除单个文档 | `handlers_write.go` |
| `bulkWrite` | 批量混合写（六种操作，有序/无序） | `handlers_write.go` |
| `aggregate` | 聚合管道（$match/$group/$sort/$project/$skip/$limit/$count） | `handlers.go` |
| `explain` | 解释查询执行计划（COLLSCAN / IXSCAN + 执行统计） | `handlers_explain.go` |
| `listDatabases` | 列出所有数据库及大小 | `handlers_meta.go` |
| `listCollections` | 列出当前库下的集合 | `handlers_meta.go` |
| `dbStats` | 数据库级统计（集合数/文档数/大小） | `handlers_meta.go` |
| `collStats` | 集合级统计（文档数/大小） | `handlers_meta.go` |
| `serverStatus` | 服务器运行指标（opcounters/延迟分位数） | `handlers_meta.go` |
| `create` | 创建集合（惰性） | `handlers_meta.go` |
| `drop` | 删除集合（文档 + 索引） | `handlers_meta.go` |
| `createIndexes` | 创建二级索引 | `handlers_index.go` |
| `listIndexes` | 列出集合索引 | `handlers_index.go` |
| `dropIndexes` | 删除索引（支持 `*` 全删） | `handlers_index.go` |
| `createUser` | 创建用户（SCRAM-SHA-256 凭据） | `handlers_auth.go` |
| `updateUser` | 修改口令 / 账户状态 | `handlers_auth.go` |
| `dropUser` | 删除用户 | `handlers_auth.go` |
| `usersInfo` | 查询用户信息 | `handlers_auth.go` |
| `saslStart` | SCRAM 认证第一步（client-first → server-first） | `handlers_auth.go` |
| `saslContinue` | SCRAM 认证第二步（client-final → server-final） | `handlers_auth.go` |

### 通用约定

- 所有命令文档需包含 `$db` 字段指明数据库名
- 成功响应包含 `{ok: 1.0}`；失败响应包含 `{ok: 0.0, errmsg: "...", code: N, codeName: "..."}`
- 命令名大小写不敏感（dispatch 中统一转为小写匹配）

---

### hello / isMaster

握手命令，用于驱动初始化时确定服务器能力。

**请求格式：**

```javascript
// mongosh
db.hello()
// 或
db.isMaster()
```

**响应格式：**

```json
{
  "ismaster": true,
  "isWritablePrimary": true,
  "maxBsonObjectSize": 16777216,
  "maxMessageSizeBytes": 50331648,
  "maxWriteBatchSize": 100000,
  "localTime": "2024-01-01T00:00:00Z",
  "minWireVersion": 0,
  "maxWireVersion": 17,
  "readOnly": false,
  "ok": 1.0
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `ismaster` | bool | 服务器是否为可写主节点 |
| `maxBsonObjectSize` | int32 | 单文档最大字节数（16MB） |
| `maxMessageSizeBytes` | int32 | 单消息最大字节数（48MB） |
| `maxWriteBatchSize` | int32 | 批量写入最大文档数 |
| `maxWireVersion` | int32 | 最高线路协议版本（17，对应 MongoDB 6.0） |

---

### ping

用于健康检查，确认服务器是否存活。

**请求格式：**

```javascript
// mongosh
db.ping()
```

**响应格式：**

```json
{ "ok": 1.0 }
```

---

### buildInfo

返回服务器版本信息，部分驱动据此调整行为。

**请求格式：**

```javascript
// mongosh
db.buildInfo()
// 或 db.serverStatus()
```

**响应格式：**

```json
{
  "version": "6.0.0-godb",
  "gitVersion": "godb",
  "versionArray": [6, 0, 0, 0],
  "ok": 1.0
}
```

---

### insert

插入一个或多个文档。`_id` 缺失时自动生成 ObjectID；`_id` 重复时返回 `CodeDuplicateKey` (11000)。

**请求格式：**

```javascript
// mongosh
db.users.insertOne({ name: "Alice", age: 30 })
db.users.insertMany([{ name: "Bob", age: 25 }, { name: "Carol", age: 35 }])
```

**OP_MSG 协议格式：**

```javascript
// insert 命令
{
  insert: "users",      // 集合名
  documents: [          // 文档数组
    { name: "Alice", age: 30 },
    { name: "Bob", age: 25 }
  ],
  $db: "testdb"         // 数据库名
}
```

**成功响应：**

```json
{ "n": 2, "ok": 1.0 }
```

**部分失败响应（携带 writeErrors）：**

```json
{
  "n": 1,
  "writeErrors": [{
    "index": 1,
    "code": 11000,
    "errmsg": "[11000] 存在重复的 _id"
  }],
  "ok": 1.0
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `n` | int32 | 成功插入的文档数 |
| `writeErrors` | array | 写错误详情（仅部分失败时出现） |

**Go 驱动示例：**

```go
import (
    "context"
    "go.mongodb.org/mongo-driver/bson"
    "go.mongodb.org/mongo-driver/mongo"
    "go.mongodb.org/mongo-driver/mongo/options"
)

func main() {
    client, _ := mongo.Connect(context.Background(), options.Client().ApplyURI("mongodb://localhost:27017"))
    coll := client.Database("testdb").Collection("users")

    // InsertOne
    result, _ := coll.InsertOne(context.Background(), bson.M{"name": "Alice", "age": 30})
    println(result.InsertedID)

    // InsertMany
    docs := []any{
        bson.M{"name": "Bob", "age": 25},
        bson.M{"name": "Carol", "age": 35},
    }
    results, _ := coll.InsertMany(context.Background(), docs)
    println(len(results.InsertedIDs))
}
```

---

### find

查询集合中的文档，支持过滤条件、limit 限制。结果以 `cursor.firstBatch` 形式返回，cursor id 固定为 0（一次性返回，无分页游标）。

**请求格式：**

```javascript
// mongosh
db.users.find({ age: { $gte: 25 } })
db.users.find({ status: "active" }).limit(10)
```

**OP_MSG 协议格式：**

```javascript
{
  find: "users",
  filter: { age: { $gte: 25 } },
  limit: 10,
  $db: "testdb"
}
```

**响应格式：**

```json
{
  "cursor": {
    "id": 0,
    "ns": "testdb.users",
    "firstBatch": [
      { "_id": ObjectId("..."), "name": "Alice", "age": 30 },
      { "_id": ObjectId("..."), "name": "Bob", "age": 25 }
    ]
  },
  "ok": 1.0
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `cursor.id` | int64 | 游标 ID（0 表示无更多数据；非 0 表示需用 `getMore` 续取） |
| `cursor.ns` | string | 命名空间（`数据库.集合`） |
| `cursor.firstBatch` | array | 当前批次的结果文档 |

**find 命令支持的可选参数：**

| 参数 | 类型 | 说明 |
|------|------|------|
| `filter` | document | 过滤条件；空文档匹配全部 |
| `sort` | document | 排序规格，如 `{age: -1, name: 1}`；值为 1 升序、-1 降序，按字段顺序作为多级排序键 |
| `skip` | int | 跳过前 N 条（在排序后、limit 前应用） |
| `limit` | int | 返回上限（≤0 表示不限制） |
| `projection` | document | 字段投影：包含式 `{f:1}` 仅返回列出字段，排除式 `{f:0}` 剔除列出字段；`_id` 默认保留，可用 `{_id:0}` 排除；支持点号嵌套路径；除 `_id` 外不可混用包含与排除 |
| `batchSize` | int | 单批文档数；结果超过该值时返回非零 `cursor.id`，剩余部分通过 `getMore` 拉取（默认 101） |

**Go 驱动示例：**

```go
coll := client.Database("testdb").Collection("users")

// 查找所有
cursor, _ := coll.Find(context.Background(), bson.M{})
defer cursor.Close(context.Background())

// 带过滤条件
filter := bson.M{"age": bson.M{"$gte": 25}}
cursor, _ = coll.Find(context.Background(), filter)

for cursor.Next(context.Background()) {
    var doc bson.M
    cursor.Decode(&doc)
    fmt.Println(doc)
}

// FindOne
var result bson.M
coll.FindOne(context.Background(), bson.M{"name": "Alice"}).Decode(&result)
```

---

### update

更新文档，支持单条更新（`UpdateOne`）和批量更新（`UpdateMany`）。更新操作应用更新操作符（`$set`、`$unset`、`$inc`）或整体替换文档。

**请求格式：**

```javascript
// mongosh
db.users.updateOne({ name: "Alice" }, { $set: { age: 31 } })
db.users.updateMany({ status: "inactive" }, { $unset: { status: "" } })
```

**OP_MSG 协议格式：**

```javascript
{
  update: "users",
  updates: [
    {
      q: { name: "Alice" },        // 过滤条件
      u: { $set: { age: 31 } },    // 更新操作
      multi: false                  // 是否更新多条
    }
  ],
  $db: "testdb"
}
```

**响应格式：**

```json
{ "n": 1, "nModified": 1, "ok": 1.0 }
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `n` | int32 | 匹配的文档数 |
| `nModified` | int32 | 实际修改的文档数 |

**Go 驱动示例：**

```go
coll := client.Database("testdb").Collection("users")

// UpdateOne
filter := bson.M{"name": "Alice"}
update := bson.M{"$set": bson.M{"age": 31}}
result, _ := coll.UpdateOne(context.Background(), filter, update)
println(result.ModifiedCount)

// UpdateMany
filter = bson.M{"status": "inactive"}
update = bson.M{"$unset": bson.M{"status": ""}}
result, _ = coll.UpdateMany(context.Background(), filter, update)
println(result.ModifiedCount)
```

---

### delete

删除文档，支持单条删除（`DeleteOne`）和批量删除（`DeleteMany`）。

**请求格式：**

```javascript
// mongosh
db.users.deleteOne({ name: "Alice" })
db.users.deleteMany({ status: "inactive" })
```

**OP_MSG 协议格式：**

```javascript
{
  delete: "users",
  deletes: [
    {
      q: { name: "Alice" },   // 过滤条件
      limit: 1                 // 1=删一条, 0=删全部
    }
  ],
  $db: "testdb"
}
```

**响应格式：**

```json
{ "n": 1, "ok": 1.0 }
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `n` | int32 | 删除的文档数 |

**Go 驱动示例：**

```go
coll := client.Database("testdb").Collection("users")

// DeleteOne
result, _ := coll.DeleteOne(context.Background(), bson.M{"name": "Alice"})
println(result.DeletedCount)

// DeleteMany
result, _ = coll.DeleteMany(context.Background(), bson.M{"status": "inactive"})
println(result.DeletedCount)
```

---

### count

统计满足条件的文档数量。

**请求格式：**

```javascript
// mongosh
db.users.countDocuments({ age: { $gte: 25 } })
```

**OP_MSG 协议格式：**

```javascript
{
  count: "users",
  query: { age: { $gte: 25 } },
  $db: "testdb"
}
```

**响应格式：**

```json
{ "n": 42, "ok": 1.0 }
```

**Go 驱动示例：**

```go
coll := client.Database("testdb").Collection("users")
count, _ := coll.CountDocuments(context.Background(), bson.M{"age": bson.M{"$gte": 25}})
println(count)
```

---

### findAndModify

原子地查找并修改（或删除）**单个**文档，在引擎级写锁保护下执行“读-改-写”，保证相对
其他复合写操作的原子性。

**请求参数：**

| 参数 | 类型 | 说明 |
|------|------|------|
| `query` | document | 匹配条件；空文档匹配全部 |
| `sort` | document | 多字段排序，决定多条匹配时选中哪一条（如 `{age: -1}`） |
| `update` | document | 更新文档（操作符或整体替换）；与 `remove` 互斥 |
| `remove` | bool | 为 true 时删除匹配文档；与 `update`/`upsert` 互斥 |
| `new` | bool | 为 true 返回修改后文档，否则返回修改前的原始文档 |
| `upsert` | bool | 未匹配时插入新文档（由 query 等值字段 + update 构造） |
| `fields` | document | 返回文档的字段投影（含/排除，语义同 find 的 projection） |

**OP_MSG 协议格式：**

```javascript
{
  findAndModify: "users",
  query: { name: "alice" },
  sort: { age: -1 },
  update: { $inc: { age: 1 } },
  new: true,
  upsert: false,
  fields: { name: 1, age: 1, _id: 0 },
  $db: "testdb"
}
```

**响应格式：**

```json
{
  "lastErrorObject": { "n": 1, "updatedExisting": true },
  "value": { "name": "alice", "age": 31 },
  "ok": 1.0
}
```

- 命中并修改：`value` 为修改前（new=false）或修改后（new=true）文档，`updatedExisting=true`；
- upsert 插入：`lastErrorObject.upserted` 为新文档 `_id`；`value` 在 new=false 时为 `null`，new=true 时为新文档；
- 未匹配且非 upsert：`value` 为 `null`；
- 参数错误（remove 与 update 同时指定、二者皆缺、remove 与 upsert 同时为真）返回 `BadValue`。

> **与标准 MongoDB 的偏差**：upsert 构造新文档时，仅从 `query` 提取**等值标量字段**作为基础，
> 不解析 `$` 操作符条件（如 `{a: {$gt: 1}}` 不会把 `a` 写入新文档）与顶层逻辑操作符（`$and` 等）。

---

### bulkWrite

在单次调用中按顺序执行一组混合写操作。这是官方驱动 `bulkWrite` 之外额外提供的
**聚合命令入口**，便于以单命令表达混合批量写。

**请求参数：**

| 参数 | 类型 | 说明 |
|------|------|------|
| `ops` | array | 操作列表，每个元素是单键文档，键名为操作类型 |
| `ordered` | bool | 默认 true。true：遇首个错误即停；false：记录错误并继续 |

支持的操作（每个元素形如 `{<opType>: <args>}`）：

| 操作 | 参数 |
|------|------|
| `insertOne` | `{document}` |
| `updateOne` / `updateMany` | `{filter, update, upsert?}` |
| `replaceOne` | `{filter, replacement, upsert?}` |
| `deleteOne` / `deleteMany` | `{filter}` |

**OP_MSG 协议格式：**

```javascript
{
  bulkWrite: "users",
  ordered: true,
  ops: [
    { insertOne: { document: { _id: 3, name: "carol" } } },
    { updateOne: { filter: { _id: 1 }, update: { $set: { age: 30 } }, upsert: true } },
    { replaceOne: { filter: { _id: 2 }, replacement: { name: "bob2" } } },
    { deleteMany: { filter: { retired: true } } }
  ],
  $db: "testdb"
}
```

**响应格式：**

```json
{
  "insertedCount": 1,
  "matchedCount": 2,
  "modifiedCount": 2,
  "deletedCount": 1,
  "upsertedCount": 1,
  "upserted": [ { "index": 1, "_id": 1 } ],
  "ok": 1.0
}
```

- `ordered=true` 遇错：返回 `ok: 0` 并带上已完成的计数、`errmsg`/`code`/`codeName`，后续操作不执行；
- `ordered=false` 遇错：`ok: 1`，错误汇总在 `writeErrors: [{index, code, errmsg}]`，其余操作照常执行；
- `replaceOne` 的替换文档不得包含更新操作符（`$set` 等），否则返回 `BadValue`；替换保留原 `_id`。

> **与标准 MongoDB 的偏差**：本实现不提供跨操作的事务回滚（与项目“无事务”的已知限制一致）；
> 官方驱动通常把 bulkWrite 拆分为底层 insert/update/delete 命令，这里提供单命令聚合入口。
> `writeConcern: {j: true}` 已支持：启用 WAL 时确认前强制刷盘（WAL 先落盘 + 数据文件 checkpoint），
> 提供 journaling 级别的持久化保证；未启用 WAL 时退化为数据文件刷盘。其余 `writeConcern` 字段被接受但不额外处理。

---

### getMore

按 `find` / `aggregate` 返回的非零游标 ID 分批拉取后续结果。当结果集超过 `batchSize` 限制时，使用该命令继续拉取剩余结果。

---

#### 功能描述

`getMore` 是 MongoDB 游标协议的核心组成部分，允许：
- 控制单次往返的内存占用，避免一次性将超大结果集加载到内存
- 实现流式处理，客户端可以边拉取边处理
- 服务端在游标空闲超时后自动回收资源

---

#### 参数说明

| 参数名称 | 类型 | 是否必填 | 默认值 | 详细说明 |
|---------|------|---------|--------|---------|
| `getMore` | int64 (NumberLong) | 是 | - | **游标 ID**。由 `find` 或 `aggregate` 返回，必须与原命令返回的 `cursor.id` 一致 |
| `collection` | string | 是 | - | **集合名称**。该游标所属的集合名，必须与原查询的集合一致 |
| `batchSize` | int32 | 否 | 101 | **单批次返回文档数**。控制本次 `getMore` 返回多少文档。服务端可能返回少于该值（结果不足时） |
| `$db` | string | 是 | - | **数据库名称**。指明该操作作用在哪个数据库上 |

**参数细节：**
- 游标 ID 必须为非零 64-bit 整数；结果全部拉取完成后，最后一次返回的游标 ID 会变为 0
- 较大的 `batchSize` 减少网络往返，但增加单次内存占用；较小值相反，推荐 100-1000

---

#### 使用示例

**mongosh 自动使用**（通常无需手动调用）：
```javascript
// mongosh 游标遍历自动触发 getMore
var cursor = db.users.find({age: {$gte: 18}}).batchSize(10);
cursor.forEach(function(doc) {
    printjson(doc);  // 当前批次耗尽自动调用 getMore
});
```

**手动调用示例**（调试用）：
```javascript
// 首次查询获取游标
var res = db.runCommand({
    find: "users",
    filter: {age: {$gte: 18}},
    batchSize: 2,
    $db: "test"
});
var cursorId = res.cursor.id;

// 拉取下一个批次
var next = db.runCommand({
    getMore: cursorId,
    collection: "users",
    batchSize: 10,
    $db: "test"
});
printjson(next.cursor.nextBatch);
```

**Go 驱动示例**（自动处理）：
```go
cursor, err := coll.Find(context.TODO(), bson.M{"age": bson.M{"$gte": 18}})
for cursor.Next(context.TODO()) {
    // 驱动在当前批次耗尽时自动调用 getMore
    var doc bson.M
    cursor.Decode(&doc)
}
```

**OP_MSG 协议格式：**
```javascript
{
  "getMore": NumberLong("789456123"),
  "collection": "users",
  "batchSize": 50,
  "$db": "testdb"
}
```

---

#### 返回结果格式

**成功响应：**
```json
{
  "cursor": {
    "id": NumberLong("0"),
    "ns": "testdb.users",
    "nextBatch": [
      { "_id": 1, "name": "Alice", "age": 30 },
      { "_id": 2, "name": "Bob", "age": 25 }
    ]
  },
  "ok": 1.0
}
```

| 返回字段 | 类型 | 说明 |
|---------|------|------|
| `cursor.id` | int64 | 新的游标 ID<br>• **0** - 结果已全部返回，游标已销毁<br>• **非0** - 还有更多结果，继续用此 ID 调用 |
| `cursor.ns` | string | 命名空间 `database.collection`，与请求一致 |
| `cursor.nextBatch` | array | 当前批次拉取到的文档数组 |
| `ok` | double | `1.0` 表示成功 |

---

#### 错误处理

| 错误场景 | 错误码 | 错误码名称 | 客户端处理建议 |
|---------|-------|-----------|--------------|
| 游标不存在/已释放 | 43 | `CursorNotFound` | 重新执行原查询获取新游标 |
| 集合不存在 | 26 | `NamespaceNotFound` | 检查 `collection` 和 `$db` 参数 |
| 参数格式错误 | 2 | `BadValue` | 检查请求参数 |
| 服务器内部错误 | 1 | `InternalError` | 记录错误，可重试一次 |

**错误响应示例：**
```json
{
  "ok": 0.0,
  "errmsg": "[43] Cursor not found 123456",
  "code": 43,
  "codeName": "CursorNotFound"
}
```

---

#### 权限要求

| 场景 | 所需权限 |
|-----|---------|
| 执行 getMore | 对目标数据库的 **read** 权限 |
| `auth_enable: false`（默认） | 无权限检查 |

权限检查失败返回错误码 **13** (`CodeUnauthorized`)。

---

#### 与其他命令的关联关系

**生命周期：**
```
find/aggregate
    ↓
    返回 cursor.id ≠ 0 (结果超过 batchSize)
    ↓
客户端调用 getMore(cursor.id)
    ↓
    返回 nextBatch + 新 cursor.id
    ↓
重复直到 cursor.id = 0 → 完成，服务端自动销毁
```

**与 `killCursors` 的关系：**
- 如果客户端不再需要剩余结果，应主动调用 `killCursors` 释放资源
- 不主动调用也会在空闲超时（默认 10 分钟）后自动回收
- 对已销毁的游标调用 `getMore` 返回 43 `CursorNotFound`

**与 `find`/`aggregate`/`listCollections`/`listIndexes` 的关系：**
- 所有返回批量结果的命令都可能创建游标
- 都使用相同的 `getMore` 协议拉取后续结果

---

#### 实现细节

- **游标超时回收**：每 1 分钟扫描一次，释放超过 10 分钟未使用的游标
- **快照语义**：godb 在查询执行时生成全量结果列表，游标只是分批发送（设计取舍，简化实现）
- **内存占用**：与剩余结果文档数成正比，超大结果集建议较小的 `batchSize`
- **并发安全**：同一游标不支持并发调用，客户端应单线程顺序消费

游标不存在或已耗尽时返回错误码 `43`（`CursorNotFound`）。使用官方驱动时，游标遍历（`cursor.Next`）会自动触发 `getMore`，无需手动构造。

---

### killCursors

主动释放服务端游标，避免遍历未完成时的资源占用。

**OP_MSG 协议格式：**

```javascript
{
  killCursors: "users",
  cursors: [ NumberLong("123"), NumberLong("456") ],
  $db: "testdb"
}
```

**响应格式：**

```json
{
  "cursorsKilled": [123],
  "cursorsNotFound": [456],
  "cursorsAlive": [],
  "cursorsUnknown": [],
  "ok": 1.0
}
```

---

### aggregate

对集合执行聚合管道，按阶段顺序处理文档流。结果与 `find` 一致，以 `cursor.firstBatch` 返回，并支持 `cursor.batchSize` 分批。

**支持的阶段：**

| 阶段 | 说明 |
|------|------|
| `$match` | 按条件过滤（复用查询匹配引擎，支持全部查询操作符） |
| `$project` | 字段投影：包含/排除（1/0），或**表达式投影**（用聚合表达式生成新字段） |
| `$sort` | 多级稳定排序，如 `{qty: -1}` |
| `$skip` | 跳过前 N 条 |
| `$limit` | 限制输出 N 条 |
| `$count` | 统计数量，输出单个 `{<name>: <count>}` 文档 |
| `$group` | 按 `_id` 表达式分组，支持累加器 `$sum` / `$avg` / `$min` / `$max` / `$first` / `$last` / `$push` |
| `$unwind` | 展开数组字段，每个元素生成一条独立文档，保留其余字段 |
| `$addFields` / `$set` | 计算表达式并合并为新字段（保留原字段，不裁剪） |
| `$lookup` | 与**同库**另一集合做等值左外连接，匹配结果以数组写入指定字段 |
| `$bucket` | 按升序 `boundaries` 将文档分入区间桶，对每桶做累加器聚合（支持 `default` 桶） |
| `$facet` | 在同一输入上并行执行多个子管道，输出各自结果数组 |
| `$graphLookup` | 同库递归关联：沿 `connectFromField→connectToField` 迭代查找并汇总到 `as`（支持 `maxDepth`） |

`$group` 的 `_id` 可为 `null`（全部归一组）、字段引用（`"$field"`）或常量；累加器实参同样支持字段引用与常量（如 `{$sum: 1}` 用于计数）。

#### $unwind — 数组展开

参数支持简写字符串或文档形式：

```javascript
{ $unwind: "$tags" }
// 或带选项：
{ $unwind: { path: "$tags", preserveNullAndEmptyArrays: true } }
```

- 数组字段的每个元素生成一条文档，该字段替换为对应元素，其余字段原样复制；
- 支持点号嵌套路径（如 `"$a.b"`），展开后写回对应嵌套字段；
- 默认丢弃“空数组 / 字段缺失 / 值为 null”的文档；`preserveNullAndEmptyArrays: true` 时保留；
- 字段为非数组标量时等价于单元素数组，文档原样保留。

#### $lookup — 集合关联

```javascript
{
  $lookup: {
    from: "products",       // 关联集合名（与当前集合同库）
    localField: "sku",      // 本地匹配字段
    foreignField: "code",   // 外部匹配字段
    as: "products"          // 输出字段名，存放匹配到的外部文档数组
  }
}
```

- 对每条输入文档，取 `localField` 值，在 `from` 集合中查找 `foreignField` 等值的全部文档，以数组写入 `as`；
- 无匹配时 `as` 为空数组（左外连接语义）；
- 实现为哈希关联（一次加载外部集合建立值→文档索引），复杂度约 O(n+m)；
- **注意**：`from` 集合须与当前集合位于同一数据库；四个参数（from/localField/foreignField/as）缺一即报错 `BadValue`。

#### 表达式投影（$project）

当 `$project` 的字段值不是纯 `1/0` 时启用表达式求值，可用聚合表达式计算并生成新字段：

```javascript
{
  $project: {
    _id: 0,
    total:  { $multiply: ["$price", "$qty"] },     // 算术
    name:   { $toUpper: "$firstName" },            // 字符串
    grade:  { $cond: [ { $gte: ["$score", 60] }, "及格", "不及格" ] }, // 条件
    nick:   { $ifNull: ["$nickname", "匿名"] },     // 空值兜底
    ntags:  { $size: "$tags" }                     // 数组长度
  }
}
```

支持的表达式操作符：

| 类别 | 操作符 |
|------|--------|
| 字段引用 | `"$field"`、`"$a.b.c"`（点号嵌套） |
| 字面量 | 数字/布尔/字符串，或 `{$literal: <v>}` 显式字面量 |
| 算术 | `$add` `$subtract` `$multiply` `$divide` `$mod` |
| 字符串 | `$concat` `$toUpper` `$toLower` `$strLenCP` |
| 比较 | `$eq` `$ne` `$gt` `$gte` `$lt` `$lte`（返回布尔） |
| 逻辑 | `$and` `$or` `$not` |
| 条件 | `$cond`（数组或 `{if,then,else}` 形式）、`$ifNull` |
| 数组 | `$size` |

> 错误处理：算术/字符串操作数类型不匹配返回 `TypeMismatch`；除零、操作数个数错误、未知操作符、空 `$project`、`$literal` 之外与其他字段混用等均返回 `BadValue`。字段引用缺失时求值为 `null`（由后续运算按 MongoDB 语义处理）。

**OP_MSG 协议格式：**

```javascript
{
  aggregate: "sales",
  pipeline: [
    { $match: { cat: "a" } },
    { $group: { _id: "$cat", total: { $sum: "$qty" }, cnt: { $sum: 1 } } },
    { $sort: { _id: 1 } }
  ],
  cursor: {},
  $db: "testdb"
}
```

**响应格式：**

```json
{
  "cursor": {
    "id": 0,
    "ns": "testdb.sales",
    "firstBatch": [ { "_id": "a", "total": 30, "cnt": 2 } ]
  },
  "ok": 1.0
}
```

---

### explain

解释一条查询命令“将如何被执行”，而不真正返回结果文档。用于验证二级索引是否被命中，
以及扫描/返回的文档规模，是调优与教学演示的关键能力。

MongoDB 约定 explain 以被包裹命令的形式下发。当前支持内层 `find` 与 `count`：

**OP_MSG 协议格式：**

```javascript
{
  explain: { find: "users", filter: { city: "bj" } },
  verbosity: "executionStats",   // 可选；本实现始终返回 executionStats
  $db: "testdb"
}
```

**响应格式（verbosity=allPlansExecution，默认）：**

```json
{
  "queryPlanner": {
    "namespace": "testdb.users",
    "winningPlan": { "stage": "IXSCAN", "planKind": "EQ", "indexName": "city_1", "keyPattern": { "city": 1 } },
    "sortInMemory": false,
    "rejectedPlans": []
  },
  "executionStats": {
    "nReturned": 2,
    "totalKeysExamined": 2,
    "totalDocsExamined": 2,
    "executionTimeMicros": 37
  },
  "allPlansExecution": [ { ...executionStats } ],
  "ok": 1.0
}
```

**verbosity 三种模式：**

| 模式 | queryPlanner | executionStats | allPlansExecution |
|------|:---:|:---:|:---:|
| `queryPlanner` | ✓ | — | — |
| `executionStats` | ✓ | ✓ | — |
| `allPlansExecution`（默认） | ✓ | ✓ | ✓ |

**关键字段：**

| 字段 | 说明 |
|------|------|
| `winningPlan.stage` | `COLLSCAN`（全表扫描）或 `IXSCAN`（命中等值/$in/范围/sort 索引） |
| `winningPlan.planKind` | 命中方式：`EQ` / `IN` / `RANGE` / `SORT`（仅 IXSCAN） |
| `winningPlan.indexName` / `keyPattern` | 命中的索引名与字段定义（仅 IXSCAN） |
| `queryPlanner.sortInMemory` | `false` 表示排序由索引顺序满足，免排序 |
| `executionStats.nReturned` | 通过过滤条件后返回的文档数 |
| `executionStats.totalKeysExamined` | 索引候选主键数（仅 IXSCAN 有意义） |
| `executionStats.totalDocsExamined` | 实际读取并复核的文档数 |

- 命中等值索引时 `stage=IXSCAN`，`totalDocsExamined` 仅为候选主键对应文档数；
- 无可用索引时 `stage=COLLSCAN`，`totalDocsExamined` 等于集合内文档总数；
- 内层命令非 `find`/`count` 或参数非法时返回 `BadValue`。

> **兼容性说明**：本实现返回 `queryPlanner`、`executionStats`、`allPlansExecution` 三段结构，
> 响应格式与 MongoDB 官方 explain 兼容度 >90%。`sortInMemory` 为扩展字段（官方不直接输出）。

---

### createIndexes / listIndexes / dropIndexes

管理集合的二级索引。二级索引为指定字段建立“字段值 → 文档主键”的倒排映射，
使**等值查询**从全表扫描 O(n) 降为按候选主键定位。索引在插入/更新/删除时自动维护，
创建时会回填现有文档。

> 注意：索引目录（名称与字段定义）持久化到底层存储，进程重启后自动恢复并回填倒排桶；
> 倒排桶本身不落盘。等值查询（字面量或 `{$eq: v}`）且过滤条件覆盖索引全部字段时命中；
> **单字段索引额外维护有序条目列表**，支持范围查询（`$gt/$gte/$lt/$lte`，O(log n) 定位）、
> `$in` 多值命中，以及 `sort` 免排序（按索引顺序输出，`explain` 报告 `sortInMemory=false`）；
> 复合索引的范围前缀命中暂未实现，此类查询回退全表扫描。

**createIndexes：**

```javascript
{
  createIndexes: "users",
  indexes: [
    { key: { city: 1 }, name: "city_1" },
    { key: { city: 1, age: -1 } }   // 省略 name 时自动生成 "city_1_age_-1"
  ],
  $db: "testdb"
}
// 响应：{ numIndexesBefore: 0, numIndexesAfter: 2, ok: 1.0 }
```

**TTL 索引（自动过期）：** 单字段索引携带 `expireAfterSeconds` 即为 TTL 索引，
后台回收器周期性删除「时间字段值 + expireAfterSeconds < now」的文档（字段需为
时间类型；缺失或非时间类型的文档不过期）。

```javascript
{
  createIndexes: "sessions",
  indexes: [ { key: { createdAt: 1 }, name: "ttl", expireAfterSeconds: 3600 } ],
  $db: "testdb"
}
// listIndexes 会在该索引上返回 expireAfterSeconds 字段。
```

**listIndexes：** 以 `cursor.firstBatch` 返回索引定义。

```javascript
{ listIndexes: "users", $db: "testdb" }
// 响应 firstBatch: [ { v: 2, key: { city: 1 }, name: "city_1" } ]
```

**dropIndexes：** 按名删除；`index: "*"` 删除全部索引。

```javascript
{ dropIndexes: "users", index: "city_1", $db: "testdb" }
// 响应：{ ok: 1.0 }；索引不存在时返回错误码 26（NamespaceNotFound）
```

**Go 驱动示例：**

```go
coll := client.Database("testdb").Collection("users")
coll.Indexes().CreateOne(context.Background(), mongo.IndexModel{
    Keys: bson.D{{Key: "city", Value: 1}},
})
```

---

## 认证与用户管理（SCRAM-SHA-256）

godb 实现了 RFC 5802 / RFC 7677 定义的 SCRAM-SHA-256 认证。相较明文口令，服务端
**只存储 salt、迭代次数、StoredKey、ServerKey**，绝不保存明文口令或可直接登录的等价物；
认证通过随机 nonce + PBKDF2 加盐迭代抵御重放与离线字典攻击，并通过 ServerSignature
实现服务端到客户端的互相认证（抵御中间人伪造服务端）。

### 安全参数

| 参数 | 取值 | 说明 |
|------|------|------|
| 哈希 | SHA-256 | 见 RFC 7677 |
| 盐长度 | ≥16 字节 | CSPRNG（`crypto/rand`）生成 |
| 迭代次数 | 默认 15000，下限 4096 | PBKDF2-HMAC-SHA-256（RFC 7677 §4 要求 ≥4096） |
| nonce | 24 字节（base64） | CSPRNG 生成，client/server 各一段 |
| 会话令牌 | 256 位 | CSPRNG 生成，默认 30 分钟过期 |

### createUser

```javascript
{ createUser: "alice", pwd: "Str0ng!pw", roles: ["readWrite"], $db: "app" }
// 成功：{ ok: 1.0 }
```

强口令策略（默认）：长度 ≥8，且至少各含一个大写、小写、数字、特殊字符；不满足返回 `BadValue`。
重复用户返回 `UserAlreadyExists`（51003）。`roles` 元素可为字符串或 `{role, db}` 文档。

### updateUser

```javascript
// 改密（同样强制口令策略）
{ updateUser: "alice", pwd: "NewStr0ng!pw", $db: "app" }
// 改账户状态：active（启用）| disabled（禁用，禁止认证）
{ updateUser: "alice", status: "disabled", $db: "app" }
```

### dropUser / usersInfo

```javascript
{ dropUser: "alice", $db: "app" }
{ usersInfo: "alice", $db: "app" }   // 或 usersInfo: 1 列出全部
// usersInfo 响应仅含 user/db/status/mechanisms/roles，绝不返回 storedKey/serverKey
```

### 认证握手（saslStart / saslContinue）

完整四步握手（RFC 5802 §5）：

```
客户端 --- saslStart(payload=client-first) ------> 服务端
客户端 <-- {conversationId, payload=server-first} - 服务端   （salt/iterations/combined-nonce）
客户端 --- saslContinue(payload=client-final) ----> 服务端   （携带 ClientProof）
客户端 <-- {done:true, payload=server-final, sessionToken} - 服务端   （ServerSignature + 会话令牌）
```

**saslStart：**

```javascript
{ saslStart: 1, mechanism: "SCRAM-SHA-256", payload: <client-first>, $db: "app" }
// 响应：{ conversationId: 1, done: false, payload: <server-first>, ok: 1.0 }
```

**saslContinue：**

```javascript
{ saslContinue: 1, conversationId: 1, payload: <client-final>, $db: "app" }
// 成功：{ conversationId: 1, done: true, payload: <server-final>, sessionToken: "<token>", ok: 1.0 }
```

- `payload` 支持二进制或 base64 字符串；`server-final` 含 `v=<ServerSignature>`，客户端据此完成互认；
- 认证成功后签发 `sessionToken`（高熵、带过期），用于后续请求的身份标识；
- 失败（口令错误 / 未知用户 / 禁用账户 / nonce 篡改 / channel binding 篡改 / 无效 conversationId）
  统一返回 `AuthenticationFailed`（18），不区分“用户不存在”与“口令错误”以抗用户名枚举。

### 安全设计要点

- **抗离线字典/彩虹表**：PBKDF2 加盐迭代（默认 15000 次），显著抬高离线爆破成本；
- **抗重放**：每次会话使用 CSPRNG 随机 nonce，server nonce 必须以 client nonce 为前缀，
  且 client-final 的 nonce 必须等于 combined-nonce；conversationId 用后即弃，无法重放；
- **抗中间人**：客户端用 ServerSignature 校验服务端身份；channel-binding 字段被校验，
  篡改（如剥离 CB）会导致校验失败；
- **抗用户名枚举**：未知用户仍返回结构合法的 server-first（用基于用户名的确定性伪盐），
  将失败推迟到证明校验阶段统一返回；
- **恒定时间比较**：所有密钥/证明/签名比较使用 `crypto/subtle.ConstantTimeCompare`，防时序侧信道；
- **最小化存储**：只存 StoredKey/ServerKey，泄露后无法直接登录；
- **审计日志**：createUser / 改密 / 改状态 / dropUser / 认证成功/失败均写入结构化日志（含 db、user、result）。

### 与标准 MongoDB / RFC 的偏差

- **SASLprep（RFC 4013）**：为保持零外部依赖，口令规范化直接使用原始 UTF-8 字节，
  对 ASCII 与绝大多数口令等价；含特殊 Unicode 组合字符时可能与严格 SASLprep 有差异；
- **channel binding**：实现 GS2 flag `n`/`y`（不使用真实 CB）并校验其一致性；客户端请求
  真实 CB（`p=`）会被拒绝，因未与 TLS 层协商 tls-server-end-point；
- **鉴权（授权）**：命令级鉴权（RBAC）已实现为可选能力，通过 `auth_enable: true` 启用。
  启用后，认证用户按角色（read/readWrite/dbAdmin/userAdmin/dbOwner/root）判定命令权限；
  角色在每次鉴权时从 userStore 动态读取，支持**动态角色更新**——管理员执行 updateUser
  变更角色后，无需重启服务或重连即对后续命令即时生效。未认证连接被拒绝执行数据命令。
  默认为关闭（`auth_enable: false`），保持嵌入式/开发场景零摩擦，与既有特性兼容。
- **传输加密**：SCRAM 抵御口令泄露，但为防网络嗅探仍建议启用 TLS（`Options.TLSConfig`）。

---

## 查询操作符

godb 支持以下查询操作符，用于构建过滤条件。所有操作符均在 `internal/query/matcher.go` 中实现。

### 比较操作符

| 操作符 | 描述 | 示例 |
|--------|------|------|
| `$eq` | 等于（也是隐式相等默认行为） | `{age: {$eq: 30}}` 等价于 `{age: 30}` |
| `$ne` | 不等于 | `{age: {$ne: 30}}` |
| `$gt` | 大于 | `{age: {$gt: 25}}` |
| `$gte` | 大于等于 | `{age: {$gte: 25}}` |
| `$lt` | 小于 | `{age: {$lt: 60}}` |
| `$lte` | 小于等于 | `{age: {$lte: 60}}` |

### 集合操作符

| 操作符 | 描述 | 示例 |
|--------|------|------|
| `$in` | 值在给定数组中 | `{status: {$in: ["A", "B"]}}` |
| `$nin` | 值不在给定数组中 | `{status: {$nin: ["C", "D"]}}` |

### 逻辑操作符

| 操作符 | 描述 | 示例 |
|--------|------|------|
| `$and` | 所有条件均满足 | `{$and: [{age: {$gte: 25}}, {status: "active"}]}` |
| `$or` | 任一条件满足 | `{$or: [{age: {$lt: 18}}, {age: {$gt: 60}}]}` |
| `$nor` | 所有条件均不满足 | `{$nor: [{status: "banned"}, {status: "deleted"}]}` |
| `$not` | 对子条件取反 | `{age: {$not: {$gte: 18}}}`（等价于 `age < 18`） |

### 其他操作符

| 操作符 | 描述 | 示例 |
|--------|------|------|
| `$exists` | 字段是否存在 | `{email: {$exists: true}}` |
| `$regex` | 正则表达式匹配 | `{name: {$regex: "^A"}}` |
| `$size` | 数组长度等于 n | `{tags: {$size: 3}}` |
| `$all` | 数组包含全部给定元素 | `{tags: {$all: ["go", "db"]}}` |
| `$mod` | 字段值对 divisor 取模等于 remainder | `{n: {$mod: [4, 0]}}` |
| `$type` | 字段值的 BSON 类型别名匹配 | `{n: {$type: "double"}}` |
| `$elemMatch` | 数组中存在元素满足子条件 | `{scores: {$elemMatch: {$gt: 50, $lt: 80}}}` |

### 隐式相等

当过滤条件中某个字段的值不是操作符文档（即不包含 `$` 开头的键）时，视为隐式相等，等价于 `$eq`：

```javascript
// 以下两种写法等价
{ name: "Alice" }
{ name: { $eq: "Alice" } }
```

### 查询示例

```javascript
// 复合条件查询
db.users.find({
  age: { $gte: 18, $lte: 60 },
  status: { $in: ["active", "pending"] },
  $or: [
    { role: "admin" },
    { level: { $gte: 5 } }
  ]
})

// 正则匹配 + 字段存在检查
db.users.find({
  name: { $regex: "^张" },
  email: { $exists: true }
})
```

---

## 更新操作符

godb 支持以下更新操作符，所有操作符均在 `internal/engine/crud.go` 中实现。

### 操作符列表

| 操作符 | 描述 | 示例 |
|--------|------|------|
| `$set` | 设置字段值（字段不存在则创建） | `{$set: {name: "Alice", age: 30}}` |
| `$unset` | 删除字段 | `{$unset: {temp_field: ""}}` |
| `$inc` | 对数字字段自增（支持负数自减） | `{$inc: {age: 1, score: -5}}` |
| `$mul` | 对数字字段相乘（字段缺失结果为 0） | `{$mul: {price: 1.1}}` |
| `$min` | 仅当给定值更小时更新 | `{$min: {low: 5}}` |
| `$max` | 仅当给定值更大时更新 | `{$max: {high: 100}}` |
| `$rename` | 字段重命名 | `{$rename: {old: "new"}}` |
| `$push` | 向数组尾部追加元素 | `{$push: {tags: "go"}}` |
| `$pull` | 从数组移除匹配元素 | `{$pull: {tags: "go"}}` |
| `$pop` | 移除数组首(-1)/尾(1)元素 | `{$pop: {tags: 1}}` |
| `$addToSet` | 仅当不存在时向数组追加 | `{$addToSet: {tags: "go"}}` |

### 整体替换

当更新文档不包含任何操作符（键名不以 `$` 开头）时，执行整体替换，保留原文档的 `_id`：

```javascript
// 将文档整体替换为 {name: "Bob", email: "bob@example.com"}，保留 _id
db.users.updateOne({ _id: ObjectId("...") }, { name: "Bob", email: "bob@example.com" })
```

### 更新示例

```javascript
// $set：设置字段
db.users.updateOne(
  { name: "Alice" },
  { $set: { age: 31, status: "active" } }
)

// $unset：删除字段
db.users.updateMany(
  { status: "temp" },
  { $unset: { temp_field: "" } }
)

// $inc：自增/自减
db.users.updateOne(
  { name: "Bob" },
  { $inc: { login_count: 1, remaining_attempts: -1 } }
)

// 组合使用
db.users.updateOne(
  { name: "Charlie" },
  { $set: { last_login: ISODate() }, $inc: { login_count: 1 } }
)
```

---

## 错误码

godb 统一使用 `internal/errs/errs.go` 定义错误码，部分错误码与 MongoDB 官方保持一致，以兼容标准客户端。

| 错误码 | 常量名 | 描述 | 使用场景 |
|--------|--------|------|----------|
| 0 | `CodeOK` | 无错误 | 操作成功 |
| 1 | `CodeInternalError` | 服务器内部错误 | 序列化失败、磁盘 I/O 错误、CRC 校验失败 |
| 2 | `CodeBadValue` | 参数值非法 | 集合名为空、操作符参数类型错误、正则表达式非法 |
| 9 | `CodeFailedToParse` | 解析失败 | 命令文档解析错误 |
| 14 | `CodeTypeMismatch` | 类型不匹配 | `$inc` 目标字段不是数字类型 |
| 26 | `CodeNamespaceNotFound` | 命名空间不存在 | 键不存在、集合不存在 |
| 59 | `CodeCommandNotFound` | 命令不支持 | 未知命令名 |
| 11000 | `CodeDuplicateKey` | 唯一键冲突 | `_id` 重复插入 |
| 43 | `CodeCursorNotFound` | 游标不存在或已耗尽 | `getMore` 无效游标 |
| 18 | `CodeAuthenticationFailed` | 认证失败 | 口令错误、协议违规、机制不支持 |
| 11 | `CodeUserNotFound` | 用户不存在 | `updateUser`/`dropUser` 目标缺失 |
| 51003 | `CodeUserAlreadyExists` | 用户已存在 | `createUser` 重复用户名 |
| 13 | `CodeUnauthorized` | 未授权 | 未认证或权限不足 |

**错误响应格式：**

```json
{
  "ok": 0.0,
  "errmsg": "[11000] 存在重复的 _id",
  "code": 11000,
  "codeName": "DuplicateKey"
}
```

---

## 连接示例

### mongosh

```bash
# 默认端口连接
mongosh mongodb://localhost:27017

# 指定数据库
mongosh mongodb://localhost:27017/testdb

# 测试连接
mongosh mongodb://localhost:27017 --eval "db.ping()"
```

### Go 驱动

```go
package main

import (
    "context"
    "fmt"
    "log"
    "time"

    "go.mongodb.org/mongo-driver/bson"
    "go.mongodb.org/mongo-driver/mongo"
    "go.mongodb.org/mongo-driver/mongo/options"
)

func main() {
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()

    // 连接 godb 服务器
    client, err := mongo.Connect(ctx, options.Client().ApplyURI("mongodb://localhost:27017"))
    if err != nil {
        log.Fatal(err)
    }
    defer client.Disconnect(ctx)

    // Ping 确认连接
    if err := client.Ping(ctx, nil); err != nil {
        log.Fatal("ping 失败:", err)
    }
    fmt.Println("已连接到 godb")

    db := client.Database("testdb")
    coll := db.Collection("users")

    // CRUD 示例
    coll.InsertOne(ctx, bson.M{"name": "Alice", "age": 30})

    var result bson.M
    coll.FindOne(ctx, bson.M{"name": "Alice"}).Decode(&result)
    fmt.Println(result)
}
```

### Python 驱动（pymongo）

```python
from pymongo import MongoClient

client = MongoClient("mongodb://localhost:27017")
db = client.testdb
coll = db.users

# 插入
coll.insert_one({"name": "Alice", "age": 30})

# 查询
doc = coll.find_one({"name": "Alice"})
print(doc)

# 更新
coll.update_one({"name": "Alice"}, {"$set": {"age": 31}})

# 删除
coll.delete_one({"name": "Alice"})
```

### Node.js 驱动

```javascript
const { MongoClient } = require('mongodb');

async function main() {
    const client = new MongoClient('mongodb://localhost:27017');
    await client.connect();
    const db = client.db('testdb');
    const coll = db.collection('users');

    // 插入
    await coll.insertOne({ name: 'Alice', age: 30 });

    // 查询
    const doc = await coll.findOne({ name: 'Alice' });
    console.log(doc);

    await client.close();
}
main().catch(console.error);
```

---

## 限制说明

- 二级索引仅支持内存态：单字段索引支持等值与范围命中，复合索引仅支持等值命中（见上文说明）；
- 聚合管道逐阶段内存执行，`$sort` 超阈值时启用外部归并排序溢写；已支持 `$bucket`/`$facet`/`$graphLookup`（同库）；
- 不支持多文档事务（InsertMany/bulkWrite 失败不回滚）；`writeConcern:{j:true}` 提供 journaling 刷盘（需启用 WAL）；
- 命令级鉴权（RBAC）已实现为可选能力（`auth_enable`），暂不支持细粒度库/集合级权限与分片；
- TTL 自动过期已支持（单字段时间索引 + 后台回收），暂不支持 Schema 校验与变更流（Change Stream）；
- 单文档最大 16MB（BSON 限制）；
- 大结果集游标为快照语义，占用与结果规模成正比的内存。