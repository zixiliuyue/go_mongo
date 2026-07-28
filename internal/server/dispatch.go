// Package server 实现 MongoDB 兼容的网络服务器与命令分发。
//
// 本文件负责将解析出的命令文档（bson.D）分发到具体处理逻辑，
// 支持的命令包括：握手类（hello/isMaster/ping/buildInfo 等）与
// 数据操作类（insert/find/update/delete/count 等）。
package server

import (
	"strings"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// commandContext 承载单条命令处理所需的上下文。
type commandContext struct {
	engine  *engine.Engine
	dbName  string       // 命令所属数据库名（取自命令文档的 $db 字段）
	command bson.D       // 完整命令文档
	conn    *connContext // 连接级认证状态，供鉴权与认证握手回写身份使用
}

// firstKey 返回命令文档的首个键，MongoDB 约定首个键即命令名。
func firstKey(cmd bson.D) (string, any) {
	if len(cmd) == 0 {
		return "", nil
	}
	return cmd[0].Key, cmd[0].Value
}

// lookup 在命令文档中按键查找值，找不到返回 nil。
func lookup(cmd bson.D, key string) any {
	for _, e := range cmd {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

// dispatch 根据命令名分发处理，返回响应文档。
// 任何命令处理失败都会转换为 MongoDB 风格的错误响应，而非中断连接。
// 在分发前先执行命令级鉴权（若启用），未授权的命令直接返回 Unauthorized。
func (s *Server) dispatch(cc *connContext, cmd bson.D) bson.D {
	name, _ := firstKey(cmd)
	dbName, _ := lookup(cmd, "$db").(string)

	ctx := &commandContext{engine: s.engine, dbName: dbName, command: cmd, conn: cc}

	if err := s.authorize(ctx, name); err != nil {
		return errorResponse(err)
	}

	switch strings.ToLower(name) {
	case "hello", "ismaster", "isMaster":
		return helloResponse()
	case "ping":
		return okResponse()
	case "buildinfo":
		return buildInfoResponse()
	case "getlasterror":
		return okResponse()
	case "insert":
		return s.handleInsert(ctx)
	case "find":
		return s.handleFind(ctx)
	case "getmore":
		return s.handleGetMore(ctx)
	case "killcursors":
		return s.handleKillCursors(ctx)
	case "update":
		return s.handleUpdate(ctx)
	case "delete":
		return s.handleDelete(ctx)
	case "count":
		return s.handleCount(ctx)
	case "findandmodify":
		return s.handleFindAndModify(ctx)
	case "bulkwrite":
		return s.handleBulkWrite(ctx)
	case "aggregate":
		return s.handleAggregate(ctx)
	case "explain":
		return s.handleExplain(ctx)
	case "listdatabases":
		return s.handleListDatabases(ctx)
	case "listcollections":
		return s.handleListCollections(ctx)
	case "dbstats":
		return s.handleDBStats(ctx)
	case "collstats":
		return s.handleCollStats(ctx)
	case "serverstatus":
		return s.handleServerStatus(ctx)
	case "create":
		return s.handleCreate(ctx)
	case "drop":
		return s.handleDrop(ctx)
	case "createindexes":
		return s.handleCreateIndexes(ctx)
	case "listindexes":
		return s.handleListIndexes(ctx)
	case "dropindexes":
		return s.handleDropIndexes(ctx)
	case "createuser":
		return s.handleCreateUser(ctx)
	case "updateuser":
		return s.handleUpdateUser(ctx)
	case "dropuser":
		return s.handleDropUser(ctx)
	case "usersinfo":
		return s.handleUsersInfo(ctx)
	case "saslstart":
		return s.handleSaslStart(ctx)
	case "saslcontinue":
		return s.handleSaslContinue(ctx)
	default:
		return errorResponse(errs.Newf(errs.CodeCommandNotFound, "不支持的命令: %s", name))
	}
}

// namespace 由数据库名与集合名拼接为 "db.coll"。
func (c *commandContext) namespace(coll string) string {
	return c.dbName + "." + coll
}

// okResponse 返回 {ok: 1} 的标准成功响应。
func okResponse() bson.D {
	return bson.D{{Key: "ok", Value: 1.0}}
}

// errorResponse 将系统错误转换为 MongoDB 风格的错误响应文档。
func errorResponse(err error) bson.D {
	code := errs.CodeOf(err)
	return bson.D{
		{Key: "ok", Value: 0.0},
		{Key: "errmsg", Value: err.Error()},
		{Key: "code", Value: int32(code)},
		{Key: "codeName", Value: codeName(code)},
	}
}

// codeName 返回错误码对应的名称，兼容 MongoDB 客户端展示。
func codeName(code errs.Code) string {
	switch code {
	case errs.CodeDuplicateKey:
		return "DuplicateKey"
	case errs.CodeNamespaceNotFound:
		return "NamespaceNotFound"
	case errs.CodeCommandNotFound:
		return "CommandNotFound"
	case errs.CodeBadValue:
		return "BadValue"
	case errs.CodeFailedToParse:
		return "FailedToParse"
	case errs.CodeTypeMismatch:
		return "TypeMismatch"
	case errs.CodeCursorNotFound:
		return "CursorNotFound"
	case errs.CodeAuthenticationFailed:
		return "AuthenticationFailed"
	case errs.CodeUserNotFound:
		return "UserNotFound"
	case errs.CodeUserAlreadyExists:
		return "UserAlreadyExists"
	case errs.CodeUnauthorized:
		return "Unauthorized"
	default:
		return "InternalError"
	}
}
