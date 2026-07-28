# 开发指南

## 架构概览

godb 采用清晰的分层架构，遵循**单向依赖**原则：上层依赖下层，下层不依赖上层。

```
┌─────────────────────────────────────────────────────────┐
│                   server (网络层)                        │
│   TCP 监听 · TLS 加密 · 连接管理 · 消息编解码 · 命令分发  │
│   ┌─────────────────────────────────────────────────┐   │
│   │         dispatch.go · handlers.go               │   │
│   │         handshake.go · server.go · wire/        │   │
│   └──────────────┬──────────────────────────────────┘   │
│                  │ 依赖 engine.Engine                    │
├──────────────────▼──────────────────────────────────────┤
│                   engine (引擎层)                        │
│   集合操作 · CRUD · 更新操作符 · 指标收集 · 错误处理     │
│   ┌─────────────────────────────────────────────────┐   │
│   │         engine.go · crud.go                      │   │
│   └──────┬──────────────┬───────────────────────────┘   │
│          │ 依赖 Store    │ 依赖 query.Matcher            │
│          │ 接口          │ 依赖 metrics.Metrics          │
├──────────▼──────────────▼───────────────────────────────┤
│  query (查询引擎)    storage (存储引擎)  metrics (指标)  │
│  匹配器编译 · 操作符  日志结构 · 索引    原子计数 · 直方图│
│  字段解析 · 比较     keydir · 压缩       P50/P90/P99    │
│  ┌──────────────┐  ┌──────────────────┐  ┌───────────┐  │
│  │ matcher.go   │  │ store.go         │  │ metrics.go│  │
│  │ condition.go │  │ compact.go       │  └───────────┘  │
│  │ compare.go   │  │ record.go        │                 │
│  │ value.go     │  └──────────────────┘                 │
│  └──────────────┘                                       │
│                                                          │
│  config (配置) · logger (日志) · errs (错误码)            │
│  ┌──────────┐  ┌──────────┐  ┌──────────────────────┐   │
│  │config.go │  │logger.go │  │ errs.go              │   │
│  └──────────┘  └──────────┘  └──────────────────────┘   │
└──────────────────────────────────────────────────────────┘
```

**依赖方向：** `server` → `engine` → `query` + `storage`

各层职责：

| 层 | 包 | 职责 |
|----|-----|------|
| **网络层** | `internal/server` | TCP 监听、TLS 加密、连接管理、消息编解码、命令分发 |
| **协议层** | `internal/wire` | MongoDB Wire Protocol 的 OP_MSG / OP_QUERY 编解码 |
| **引擎层** | `internal/engine` | 集合 CRUD 操作、更新操作符（$set/$unset/$inc）、指标收集 |
| **查询层** | `internal/query` | 过滤条件编译、匹配器执行、比较操作符、字段路径解析 |
| **存储层** | `internal/storage` | 日志结构存储引擎、内存 keydir 索引、压缩（compaction） |
| **指标层** | `internal/metrics` | 原子计数器、累积直方图（P50/P90/P99） |
| **配置层** | `internal/config` | YAML 配置文件 + 环境变量加载 |
| **日志层** | `internal/logger` | 基于 slog 的结构化日志封装 |
| **错误层** | `internal/errs` | 统一错误码与错误包装 |

---

## Store 接口与依赖倒置

`engine` 层通过 `Store` 接口（定义在 `internal/engine/engine.go`）实现对存储层的依赖倒置，这是本架构的核心设计。

### 接口定义

```go
// Store 抽象了引擎层对底层存储的最小依赖。
type Store interface {
    Get(key []byte) ([]byte, error)
    Put(key, value []byte) error
    Delete(key []byte) error
    Scan(fn func(kv storage.KeyValue) error) error
}
```

### 设计动机

1. **解耦**：引擎层通过接口而非具体类型依赖存储层，替换存储实现（如 LSM-Tree、纯内存引擎）无需修改引擎层代码
2. **可测试**：单元测试中可注入内存 mock，无需真实磁盘 I/O，测试速度快、环境无关
3. **契约清晰**：接口明确了层间契约，符合"面向接口编程"原则

### 实现关系

- `storage.Store` 实现了 `engine.Store` 接口
- `engine.New(store Store, m *metrics.Metrics)` 接受任意实现了该接口的存储引擎
- 当前实现为 Bitcask 风格的日志结构存储（`internal/storage/store.go`）

---

## 包职责详情

| 包路径 | 核心文件 | 关键类型 | 职责说明 |
|--------|----------|----------|----------|
| `internal/server` | `server.go` | `Server` | TCP 服务器，连接管理，信号量背压 |
| `internal/server` | `dispatch.go` | `commandContext` | 命令名分发、响应编组 |
| `internal/server` | `handlers.go` | — | insert/find/update/delete/count 命令处理 |
| `internal/server` | `handshake.go` | — | hello/isMaster/buildInfo 握手响应 |
| `internal/wire` | `opmsg.go` | — | OP_MSG 消息编解码 |
| `internal/wire` | `opquery.go` | — | OP_QUERY 消息编解码（旧版握手） |
| `internal/wire` | `message.go` | `Message`, `Header` | 消息头部结构定义 |
| `internal/engine` | `engine.go` | `Engine`, `Collection`, `Store` | 引擎核心，依赖倒置接口 |
| `internal/engine` | `crud.go` | — | Find/Update/Delete 实现，更新操作符 |
| `internal/query` | `matcher.go` | `Matcher` | 过滤条件编译，buildOperator 操作符工厂 |
| `internal/query` | `condition.go` | `andCond`, `fieldCond`, `eqOp` 等 | 条件树节点与值操作符 |
| `internal/query` | `compare.go` | — | BSON 类型比较规则 |
| `internal/query` | `value.go` | — | 文档字段路径解析（点号路径，数组展开） |
| `internal/storage` | `store.go` | `Store` | 日志结构存储引擎，keydir 索引 |
| `internal/storage` | `record.go` | `record` | 磁盘记录格式（CRC + 头部 + key + value） |
| `internal/storage` | `compact.go` | — | 压缩回收磁盘空间 |
| `internal/metrics` | `metrics.go` | `Metrics`, `Snapshot` | 原子计数器，累积直方图 |
| `internal/config` | `config.go` | `Config` | 配置加载（YAML + 环境变量） |
| `internal/logger` | `logger.go` | `Logger` | 结构化日志（slog 封装） |
| `internal/errs` | `errs.go` | `Error`, `Code` | 统一错误码与错误包装 |

---

## 开发工作流

### Makefile 目标速查

| 命令 | 用途 | 频率 |
|------|------|------|
| `make fmt` | 格式化代码（gofmt -s） | 每次提交前 |
| `make vet` | 静态检查（go vet） | 每次提交前 |
| `make lint` | 完整静态检查（golangci-lint） | 每次提交前 |
| `make build` | 编译项目 | 每次提交前 |
| `make test` | 运行测试 + 覆盖率 | 每次提交前 |
| `make cover` | 生成 HTML 覆盖率报告 | 代码审查时 |
| `make bench` | 基准测试 | 性能敏感变更时 |
| `make tidy` | 整理依赖 | 依赖变更时 |

### 标准开发循环

```bash
# 1. 修改代码
# 2. 格式化
make fmt

# 3. 静态检查
make vet
make lint

# 4. 运行测试
make test

# 5. 确认覆盖率 ≥ 80%
# 6. 编译
make build

# 7. 提交
git add -A
git commit -m "feat: 添加新功能"
```

---

## 代码规范

### 静态检查工具

项目使用 `golangci-lint` 进行代码质量检查，配置文件 `.golangci.yml` 中启用了以下检查器：

| 检查器 | 用途 |
|--------|------|
| `gofmt` | 检查代码是否已格式化 |
| `goimports` | 检查导入语句排序与分组 |
| `govet` | Go 官方静态分析 |
| `staticcheck` | 高可信度静态分析 |
| `errcheck` | 检查未处理的错误返回值 |
| `ineffassign` | 检查无效赋值 |
| `unused` | 检查未使用的代码 |
| `gosimple` | 简化代码建议 |
| `misspell` | 检查拼写错误 |
| `unconvert` | 检查不必要的类型转换 |
| `prealloc` | 建议预分配切片 |
| `bodyclose` | 检查 HTTP 响应体是否关闭 |
| `noctx` | 检查未使用 context 的 HTTP 请求 |

### 注释规范

- 所有导出的类型、函数、常量必须包含文档注释（以 `// Package`、`// 类型名`、`// 函数名` 开头）
- 注释使用中文，保持清晰简洁
- 在多行注释中，使用缩进和列表组织结构
- 对关键设计决策，说明"为什么"而非"是什么"

### 格式化规范

- 使用 `gofmt -s` 进行格式化（`make fmt`）
- 导入语句按 标准库 / 第三方库 / 内部包 分组，组间空行分隔
- 内部包前缀在 `goimports` 配置中指定为 `github.com/gomongo/godb`

---

## 测试指南

### 测试要求

- 整体测试覆盖率要求 **≥ 80%**
- 每个包的关键路径（CRUD 操作、查询匹配、存储读写）必须有测试覆盖
- 边界情况（空集合、空文档、nil 过滤条件、不存在的键）必须覆盖
- 错误路径（CRC 校验失败、重复键、不支持的命令）必须覆盖

### 运行测试

```bash
# 运行全部测试
make test

# 运行竞态检测
make test-race

# 查看详细覆盖率
go test -coverprofile=coverage.out -covermode=atomic ./internal/...
go tool cover -func=coverage.out

# 生成 HTML 覆盖率报告
make cover
# 打开 coverage.html 查看

# 运行单个包测试
go test -v ./internal/engine/

# 运行单个测试函数
go test -v -run TestInsert ./internal/engine/
```

### 测试编写规范

- 测试文件命名为 `*_test.go`，放在与被测代码相同的包中
- 使用表格驱动测试（table-driven tests）组织测试用例
- 测试函数名使用 `TestXxx` 格式
- 对 Server 层测试，使用 `NewServer()` 配合内存 mock 而非真实网络

### 测试示例

```go
// table-driven test 示例
func TestFind(t *testing.T) {
    tests := []struct {
        name   string
        filter bson.M
        limit  int
        want   int
    }{
        {name: "空过滤条件", filter: bson.M{}, limit: 0, want: 3},
        {name: "带 limit", filter: bson.M{}, limit: 1, want: 1},
        {name: "无匹配", filter: bson.M{"age": 999}, limit: 0, want: 0},
    }
    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            got, err := coll.Find(tt.filter, tt.limit)
            if err != nil {
                t.Fatal(err)
            }
            if len(got) != tt.want {
                t.Errorf("got %d, want %d", len(got), tt.want)
            }
        })
    }
}
```

---

## Pre-commit 钩子配置

项目提供 `.pre-commit-config.yaml` 用于自动在提交前执行代码检查。

### 安装与使用

```bash
# 安装 pre-commit
pip install pre-commit

# 在仓库中安装钩子
pre-commit install

# 手动运行所有钩子
pre-commit run --all-files
```

### 配置的钩子

| 钩子 | 来源 | 作用 |
|------|------|------|
| `trailing-whitespace` | pre-commit-hooks | 检查尾部空格 |
| `end-of-file-fixer` | pre-commit-hooks | 确保文件末尾有换行 |
| `check-yaml` | pre-commit-hooks | 检查 YAML 文件格式 |
| `check-added-large-files` | pre-commit-hooks | 检查是否添加了大文件 |
| `go-fmt` | pre-commit-golang | 运行 gofmt |
| `go-vet` | pre-commit-golang | 运行 go vet |
| `go-unit-tests` | pre-commit-golang | 运行单元测试 |

---

## 如何添加新命令

### 步骤概览

1. 在 `internal/server/handlers.go` 中添加命令处理器
2. 在 `internal/server/dispatch.go` 中注册命令路由
3. （可选）在 `internal/engine/` 中添加引擎层方法
4. 添加测试覆盖

### 详细步骤

#### 步骤一：添加处理器

在 `internal/server/handlers.go` 中新增处理器函数。处理器接收 `*commandContext`，返回 `bson.D` 响应文档。

```go
// handleDistinct 处理 distinct 命令：{distinct: <coll>, key: "field", query: {...}}
func (s *Server) handleDistinct(ctx *commandContext) bson.D {
    coll, _ := firstKey(ctx.command)
    collName, _ := lookup(ctx.command, coll).(string)
    if collName == "" {
        return errorResponse(errs.New(errs.CodeBadValue, "缺少集合名"))
    }

    keyField, _ := lookup(ctx.command, "key").(string)
    filter, _ := toBSONM(lookup(ctx.command, "query"))

    collection := ctx.engine.Collection(ctx.namespace(collName))
    values, err := collection.Distinct(keyField, filter)
    if err != nil {
        return errorResponse(err)
    }

    return bson.D{
        {Key: "values", Value: values},
        {Key: "ok", Value: 1.0},
    }
}
```

#### 步骤二：注册路由

在 `internal/server/dispatch.go` 的 `dispatch` 方法中 `switch` 语句里添加新分支：

```go
case "distinct":
    return s.handleDistinct(ctx)
```

#### 步骤三：添加引擎层方法（可选）

若新命令需要引擎层支持，在 `internal/engine/crud.go` 或 `engine.go` 中添加对应方法：

```go
// Distinct 返回集合中指定字段的去重值列表。
func (c *Collection) Distinct(key string, filter bson.M) ([]any, error) {
    matcher, err := compileFilter(filter)
    if err != nil {
        return nil, err
    }
    docs, _, err := c.scanMatching(matcher, 0)
    if err != nil {
        return nil, err
    }

    seen := make(map[string]bool)
    var values []any
    for _, doc := range docs {
        if val, ok := doc[key]; ok {
            keyStr := fmt.Sprintf("%v", val)
            if !seen[keyStr] {
                seen[keyStr] = true
                values = append(values, val)
            }
        }
    }
    return values, nil
}
```

#### 步骤四：添加测试

在 `internal/server/handlers_test.go` 中添加测试用例：

```go
func TestDistinct(t *testing.T) {
    // 准备测试数据
    // 构造命令文档
    // 调用 s.DispatchCommand(cmd)
    // 验证响应
}
```

---

## 如何添加新查询操作符

godb 的查询引擎采用"编译 + 匹配"两阶段设计，添加新操作符只需修改两个文件。

### 涉及文件

| 文件 | 职责 | 修改内容 |
|------|------|----------|
| `internal/query/matcher.go` | 编译阶段：`buildOperator` 工厂函数 | 添加新操作符的 case 分支 |
| `internal/query/condition.go` | 匹配阶段：`valueOp` 接口实现 | 实现新操作符的值匹配逻辑 |

### 详细步骤

#### 步骤一：在 buildOperator 中注册

在 `internal/query/matcher.go` 的 `buildOperator` 函数中新增 `case`：

```go
func buildOperator(op string, arg any, field string) (condition, error) {
    switch op {
    // ... 已有操作符 ...
    case "$mod":
        return buildModOp(field, arg)
    default:
        return nil, errs.Newf(errs.CodeBadValue, "不支持的操作符: %s", op)
    }
}

// buildModOp 构建 $mod 操作符：{field: {$mod: [divisor, remainder]}}
func buildModOp(field string, arg any) (condition, error) {
    arr, ok := toSlice(arg)
    if !ok || len(arr) != 2 {
        return nil, errs.New(errs.CodeBadValue, "$mod 的值必须是 [divisor, remainder] 数组")
    }
    divisor, ok1 := toFloat(arr[0])
    remainder, ok2 := toFloat(arr[1])
    if !ok1 || !ok2 {
        return nil, errs.New(errs.CodeBadValue, "$mod 的 divisor 和 remainder 必须是数字")
    }
    return &fieldCond{field: field, op: &modOp{divisor: divisor, remainder: remainder}}, nil
}
```

#### 步骤二：实现 valueOp 接口

在 `internal/query/condition.go` 中新增操作符类型并实现 `valueOp` 接口：

```go
// modOp 实现 $mod：字段值 % divisor == remainder。
type modOp struct {
    divisor   float64
    remainder float64
}

func (o *modOp) match(v any) bool {
    f, ok := toFloat(v)
    if !ok {
        return false
    }
    return math.Mod(f, o.divisor) == o.remainder
}

func (o *modOp) matchMissing() bool { return false }
```

#### 步骤三：添加测试

在 `internal/query/query_test.go` 中添加测试用例，覆盖：

- 正常匹配
- 不匹配
- 字段缺失
- 字段类型错误

---

## CI/CD 流水线

### CI 流水线（`.github/workflows/ci.yml`）

在每次 push 或 PR 到 `main` 分支时触发：

```
┌─────────────┐
│ Checkout    │
└──────┬──────┘
       ▼
┌─────────────┐
│ Setup Go    │  ← Go 1.24
│ 1.24        │
└──────┬──────┘
       ▼
┌─────────────┐
│ go mod tidy │  ← 依赖检查
│ go mod      │
│ verify      │
└──────┬──────┘
       ▼
┌─────────────┐
│ gofmt -d .  │  ← 格式检查
│ (diff check) │
└──────┬──────┘
       ▼
┌─────────────┐
│ go vet      │  ← 静态检查
│ ./...       │
└──────┬──────┘
       ▼
┌─────────────┐
│ go test     │  ← 单元测试 + 竞态检测 + 覆盖率
│ -race       │
│ -cover      │
└──────┬──────┘
       ▼
┌─────────────┐
│ go tool     │  ← 输出覆盖率摘要
│ cover -func │
└──────┬──────┘
       ▼
┌─────────────┐
│ go build    │  ← 编译验证
│ ./cmd/server│
└─────────────┘
```

### Docker 流水线（`.github/workflows/docker.yml`）

在 push 到 `main` 分支时触发，自动构建并推送多架构镜像：

| 步骤 | 说明 |
|------|------|
| Checkout | 检出代码 |
| Setup Docker Buildx | 配置多架构构建环境 |
| Login to DockerHub | 登录 Docker Hub（使用 secrets） |
| Build and push | 构建 linux/amd64 + linux/arm64 镜像 |
| 镜像标签 | `:latest` + `:<commit-sha>` |

### 流水线检查清单

提交前请确保：

- [ ] 所有测试通过（`make test`）
- [ ] 代码已格式化（`make fmt`）
- [ ] 无 vet 错误（`make vet`）
- [ ] 无 lint 错误（`make lint`）
- [ ] 构建成功（`make build`）
- [ ] 覆盖率不低于 80%