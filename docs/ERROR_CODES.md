# 错误码分类文档（Error Taxonomy）

本文档说明 godb 的统一错误体系（`internal/errs`）：错误码分类、选用原则，以及它们
如何映射到 MongoDB 线路协议返回给客户端。目标是让学习者理解"一个数据库如何设计
跨层一致的错误处理"。

## 1. 设计目标

- **跨层一致**：存储层、查询层、协议层共用同一套错误类型 `*errs.Error`；
- **协议兼容**：错误码数值尽量与 MongoDB 官方一致，客户端/驱动可直接识别；
- **可追溯**：通过 `Wrap` 保留底层错误链，支持 `errors.Is` / `errors.As` 遍历。

核心类型：

```go
type Error struct {
    Code    Code   // 错误码（程序判断 + 协议返回）
    Message string // 人类可读描述
    cause   error  // 被包装的底层错误（可为 nil）
}
```

## 2. 错误码分类

| 分类 | 错误码 | 数值 | 典型场景 | 产生层 |
|------|--------|------|----------|--------|
| **通用** | `CodeOK` | 0 | 无错误 | — |
| | `CodeInternalError` | 1 | 序列化失败、存储 I/O 异常等未归类错误 | 存储/引擎 |
| **输入校验** | `CodeBadValue` | 2 | 参数值非法、文档超过大小上限 | 引擎/查询 |
| | `CodeFailedToParse` | 9 | 查询/命令文档解析失败 | 查询/协议 |
| | `CodeTypeMismatch` | 14 | 操作符参数类型不符（如 `$in` 非数组） | 查询 |
| **资源存在性** | `CodeNamespaceNotFound` | 26 | 集合/数据库不存在 | 引擎 |
| | `CodeCursorNotFound` | 43 | 游标不存在或已耗尽 | 服务器 |
| | `CodeCommandNotFound` | 59 | 不支持的命令 | 服务器 |
| **唯一性** | `CodeDuplicateKey` | 11000 | `_id` 或唯一键冲突 | 引擎 |
| **认证鉴权** | `CodeAuthenticationFailed` | 18 | 口令错误、SCRAM 协议违规 | auth/服务器 |
| | `CodeUnauthorized` | 13 | 未认证或角色权限不足 | 服务器 |
| | `CodeUserNotFound` | 11 | 用户不存在 | auth |
| | `CodeUserAlreadyExists` | 51003 | 创建用户时已存在 | auth |
| **复制/事务** | `CodeWriteConflict` | 112 | 多文档事务提交时写写冲突（可重试） | 引擎 |
| | `CodeNotWritablePrimary` | 10107 | 从节点收到写操作（应发往主节点） | 引擎 |

## 3. 如何选择正确的错误码

- **来自客户端输入的问题** → `CodeBadValue` / `CodeFailedToParse` / `CodeTypeMismatch`
  （由调用方修正请求即可解决）。
- **资源不存在** → `CodeNamespaceNotFound` / `CodeCursorNotFound` / `CodeCommandNotFound`。
- **违反约束** → `CodeDuplicateKey`（唯一性）、`CodeWriteConflict`（并发事务）。
- **权限相关** → `CodeUnauthorized`（无权限）、`CodeAuthenticationFailed`（认证失败）。
- **服务器内部/底层错误** → `CodeInternalError`；应优先用 `Wrap` 保留底层 cause，
  便于排查（如 `errs.Wrap(ioErr, CodeInternalError, "读取记录失败")`）。

**原则**：能明确归因到客户端的错误，不要用 `CodeInternalError` 兜底——那会让客户端
误以为是服务端 bug。`CodeInternalError` 只用于真正不可预期的内部故障。

## 4. 错误如何返回给客户端

服务器分发层（`internal/server/dispatch.go`）通过 `errorResponse` 把 `*errs.Error`
转换为 MongoDB 风格的错误响应文档：

```
{ "ok": 0, "code": <Code>, "codeName": "<name>", "errmsg": "<Message>" }
```

`CodeOf(err)` 负责从任意 error 提取错误码：若不是 `*errs.Error`，统一归为
`CodeInternalError`，保证协议层永远能返回一个合法的错误码。

## 5. 使用示例

```go
// 创建（无底层错误）
return errs.New(errs.CodeDuplicateKey, "存在重复的 _id")

// 格式化
return errs.Newf(errs.CodeBadValue, "文档大小 %d 超过上限 %d", size, limit)

// 包装底层错误，保留链路
if err := file.Sync(); err != nil {
    return errs.Wrap(err, errs.CodeInternalError, "WAL 刷盘失败")
}

// 判断错误码
if errs.CodeOf(err) == errs.CodeDuplicateKey {
    // 处理唯一键冲突
}
```
