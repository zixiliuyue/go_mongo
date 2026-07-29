// Package server 的多文档事务命令处理与会话绑定。
//
// 背景：引擎层已提供 engine.Transaction（缓冲写集 + 原子提交）。本文件把它接入
// 线路协议层，实现 MongoDB 4.0 风格的事务命令：
//   - startTransaction：在当前会话（由 lsid 标识）开启一个事务；
//   - commitTransaction：原子提交当前会话的事务；
//   - abortTransaction：中止当前会话的事务并丢弃全部缓冲写。
//
// 事务内的读写命令（insert/find/update/delete）通过在命令中携带 lsid 且
// autocommit:false 来路由到该会话的事务；分发器在执行前检查会话是否有活跃事务。
//
// 会话标识：MongoDB 客户端以 lsid（{id: <UUID Binary>}）标识逻辑会话。这里将
// lsid 规范化为字符串作为事务表的键；缺失 lsid 时回退到连接级单事务（便于内嵌/测试）。
package server

import (
	"fmt"
	"sync"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// txnManager 管理所有会话的活跃事务，并发安全。
type txnManager struct {
	mu   sync.Mutex
	txns map[string]*engine.Transaction // sessionKey -> 活跃事务
}

// newTxnManager 创建事务管理器。
func newTxnManager() *txnManager {
	return &txnManager{txns: make(map[string]*engine.Transaction)}
}

// isTxnControlCommand 判定命令名（小写）是否为事务控制命令。
// 这类命令自身负责事务生命周期，不应被“事务内命令路由”再次拦截。
func isTxnControlCommand(lower string) bool {
	switch lower {
	case "starttransaction", "committransaction", "aborttransaction":
		return true
	default:
		return false
	}
}

// get 返回会话的活跃事务；不存在返回 nil。
func (tm *txnManager) get(key string) *engine.Transaction {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.txns[key]
}

// begin 为会话开启事务；若已有活跃事务则返回错误（不允许嵌套）。
func (tm *txnManager) begin(key string, eng *engine.Engine) (*engine.Transaction, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if _, exists := tm.txns[key]; exists {
		return nil, errs.New(errs.CodeBadValue, "该会话已有进行中的事务")
	}
	txn := eng.BeginTransaction()
	tm.txns[key] = txn
	return txn, nil
}

// remove 移除并返回会话的活跃事务；不存在返回 nil。
func (tm *txnManager) remove(key string) *engine.Transaction {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	txn := tm.txns[key]
	delete(tm.txns, key)
	return txn
}

// count 返回当前活跃事务数，供监控与测试使用。
func (tm *txnManager) count() int {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return len(tm.txns)
}

// sessionKey 从命令中解析会话标识（lsid 的稳定字符串形式）。
// 缺失 lsid 时回退到固定键 "__default__"，等价于连接级单事务（便于内嵌/测试）。
func sessionKey(cmd bson.D) string {
	lsid := lookup(cmd, "lsid")
	if lsid == nil {
		return "__default__"
	}
	// 以 BSON 编码作为稳定键，兼容 {id: Binary} 等各种结构。
	if raw, err := bson.Marshal(bson.M{"lsid": lsid}); err == nil {
		return string(raw)
	}
	return fmt.Sprintf("%v", lsid)
}

// handleStartTransaction 处理 startTransaction 命令，为当前会话开启事务。
func (s *Server) handleStartTransaction(ctx *commandContext) bson.D {
	key := sessionKey(ctx.command)
	if _, err := s.txns.begin(key, ctx.engine); err != nil {
		return errorResponse(err)
	}
	return okResponse()
}

// handleCommitTransaction 处理 commitTransaction 命令，原子提交当前会话的事务。
func (s *Server) handleCommitTransaction(ctx *commandContext) bson.D {
	key := sessionKey(ctx.command)
	txn := s.txns.remove(key)
	if txn == nil {
		return errorResponse(errs.New(errs.CodeBadValue, "当前会话没有进行中的事务"))
	}
	if err := txn.Commit(); err != nil {
		return errorResponse(err)
	}
	return okResponse()
}

// handleAbortTransaction 处理 abortTransaction 命令，中止当前会话的事务。
func (s *Server) handleAbortTransaction(ctx *commandContext) bson.D {
	key := sessionKey(ctx.command)
	txn := s.txns.remove(key)
	if txn == nil {
		return errorResponse(errs.New(errs.CodeBadValue, "当前会话没有进行中的事务"))
	}
	if err := txn.Abort(); err != nil {
		return errorResponse(err)
	}
	return okResponse()
}

// inTransaction 判定命令是否应路由到会话的活跃事务：
// 命令携带 autocommit:false 且该会话存在活跃事务时返回该事务。
func (s *Server) inTransaction(ctx *commandContext) *engine.Transaction {
	if !autocommitFalse(ctx.command) {
		return nil
	}
	return s.txns.get(sessionKey(ctx.command))
}

// autocommitFalse 判定命令是否显式设置 autocommit:false（事务内命令的标志）。
func autocommitFalse(cmd bson.D) bool {
	v := lookup(cmd, "autocommit")
	if v == nil {
		return false
	}
	switch b := v.(type) {
	case bool:
		return !b
	default:
		return false
	}
}

// dispatchTxn 将事务内的读写命令路由到给定事务执行，返回响应文档。
// 支持 insert/find/update/delete；其余命令在事务内暂不支持，返回错误。
func (s *Server) dispatchTxn(ctx *commandContext, txn *engine.Transaction, name string) bson.D {
	switch name {
	case "insert":
		return txnInsert(ctx, txn)
	case "find":
		return txnFind(ctx, txn)
	case "update":
		return txnUpdate(ctx, txn)
	case "delete":
		return txnDelete(ctx, txn)
	default:
		return errorResponse(errs.Newf(errs.CodeBadValue, "命令 %q 暂不支持在事务内执行", name))
	}
}

// txnInsert 在事务内执行 insert。
func txnInsert(ctx *commandContext, txn *engine.Transaction) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	arr, ok := toArray(lookup(ctx.command, "documents"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "documents 必须是数组"))
	}
	tc := txn.Collection(ctx.namespace(collName))
	inserted := 0
	for _, item := range arr {
		doc, ok := toBSONM(item)
		if !ok {
			return insertResultWithError(inserted, errs.New(errs.CodeBadValue, "文档格式非法"))
		}
		if _, err := tc.InsertOne(doc); err != nil {
			return insertResultWithError(inserted, err)
		}
		inserted++
	}
	return bson.D{{Key: "n", Value: int32(inserted)}, {Key: "ok", Value: 1.0}}
}

// txnFind 在事务内执行 find（读己之写视图）。
func txnFind(ctx *commandContext, txn *engine.Transaction) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	filter, ok := toBSONM(lookup(ctx.command, "filter"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "filter 必须是文档"))
	}
	tc := txn.Collection(ctx.namespace(collName))
	docs, err := tc.Find(filter, intFromCommand(lookup(ctx.command, "limit")))
	if err != nil {
		return errorResponse(err)
	}
	batch := make(bson.A, 0, len(docs))
	for _, d := range docs {
		batch = append(batch, d)
	}
	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: int64(0)},
			{Key: "ns", Value: ctx.namespace(collName)},
			{Key: "firstBatch", Value: batch},
		}},
		{Key: "ok", Value: 1.0},
	}
}

// txnUpdate 在事务内执行 update。
func txnUpdate(ctx *commandContext, txn *engine.Transaction) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	arr, ok := toArray(lookup(ctx.command, "updates"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "updates 必须是数组"))
	}
	tc := txn.Collection(ctx.namespace(collName))
	total := 0
	for _, item := range arr {
		spec, ok := toBSONM(item)
		if !ok {
			return errorResponse(errs.New(errs.CodeBadValue, "更新项格式非法"))
		}
		q, _ := toBSONM(spec["q"])
		u, _ := toBSONM(spec["u"])
		multi, _ := spec["multi"].(bool)
		var n int
		var err error
		if multi {
			n, err = tc.UpdateMany(q, u)
		} else {
			n, err = tc.UpdateOne(q, u)
		}
		if err != nil {
			return errorResponse(err)
		}
		total += n
	}
	return bson.D{{Key: "n", Value: int32(total)}, {Key: "nModified", Value: int32(total)}, {Key: "ok", Value: 1.0}}
}

// txnDelete 在事务内执行 delete。
func txnDelete(ctx *commandContext, txn *engine.Transaction) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	arr, ok := toArray(lookup(ctx.command, "deletes"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "deletes 必须是数组"))
	}
	tc := txn.Collection(ctx.namespace(collName))
	total := 0
	for _, item := range arr {
		spec, ok := toBSONM(item)
		if !ok {
			return errorResponse(errs.New(errs.CodeBadValue, "删除项格式非法"))
		}
		q, _ := toBSONM(spec["q"])
		limit := intFromCommand(spec["limit"])
		var n int
		var err error
		if limit == 1 {
			n, err = tc.DeleteOne(q)
		} else {
			n, err = tc.DeleteMany(q)
		}
		if err != nil {
			return errorResponse(err)
		}
		total += n
	}
	return bson.D{{Key: "n", Value: int32(total)}, {Key: "ok", Value: 1.0}}
}
