// Package server 的数据操作命令处理器。
//
// 每个处理器从命令文档中提取参数，调用引擎层完成操作，
// 并按 MongoDB 约定组装响应文档（如 insert 返回 n、find 返回 cursor 等）。
package server

import (
	"github.com/gomongo/godb/internal/errs"
	"go.mongodb.org/mongo-driver/bson"
)

// toBSONM 将任意 bson 文档值统一转换为 bson.M，便于按键访问。
func toBSONM(v any) (bson.M, bool) {
	switch d := v.(type) {
	case bson.M:
		return d, true
	case bson.D:
		m := make(bson.M, len(d))
		for _, e := range d {
			m[e.Key] = e.Value
		}
		return m, true
	case map[string]any:
		return bson.M(d), true
	case nil:
		return bson.M{}, true // 空过滤条件视为匹配全部
	default:
		return nil, false
	}
}

// toArray 将命令中的数组字段统一转换为 []any。
func toArray(v any) ([]any, bool) {
	switch a := v.(type) {
	case bson.A:
		return []any(a), true
	case []any:
		return a, true
	default:
		return nil, false
	}
}

// handleInsert 处理 insert 命令：{insert: <coll>, documents: [...]}。
func (s *Server) handleInsert(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	if collName == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "缺少集合名"))
	}

	docsVal := lookup(ctx.command, "documents")
	arr, ok := toArray(docsVal)
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "documents 必须是数组"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	inserted := 0
	for _, item := range arr {
		doc, ok := toBSONM(item)
		if !ok {
			return insertResultWithError(inserted, errs.New(errs.CodeBadValue, "文档格式非法"))
		}
		if _, err := collection.InsertOne(doc); err != nil {
			return insertResultWithError(inserted, err)
		}
		inserted++
	}
	return bson.D{{Key: "n", Value: int32(inserted)}, {Key: "ok", Value: 1.0}}
}

// insertResultWithError 在部分插入成功后携带写错误信息返回。
func insertResultWithError(n int, err error) bson.D {
	return bson.D{
		{Key: "n", Value: int32(n)},
		{Key: "writeErrors", Value: bson.A{bson.D{
			{Key: "index", Value: int32(n)},
			{Key: "code", Value: int32(errs.CodeOf(err))},
			{Key: "errmsg", Value: err.Error()},
		}}},
		{Key: "ok", Value: 1.0},
	}
}

// handleFind 处理 find 命令：{find: <coll>, filter: {...}, limit: N}。
// 结果以 cursor.firstBatch 形式返回，cursor id 固定为 0（一次性返回，无分页游标）。
func (s *Server) handleFind(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	filter, ok := toBSONM(lookup(ctx.command, "filter"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "filter 必须是文档"))
	}
	limit := intFromCommand(lookup(ctx.command, "limit"))

	collection := ctx.engine.Collection(ctx.namespace(collName))
	docs, err := collection.Find(filter, limit)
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

// handleUpdate 处理 update 命令：{update: <coll>, updates: [{q, u, multi}]}。
func (s *Server) handleUpdate(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	arr, ok := toArray(lookup(ctx.command, "updates"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "updates 必须是数组"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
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
			n, err = collection.UpdateMany(q, u)
		} else {
			n, err = collection.UpdateOne(q, u)
		}
		if err != nil {
			return errorResponse(err)
		}
		total += n
	}
	return bson.D{
		{Key: "n", Value: int32(total)},
		{Key: "nModified", Value: int32(total)},
		{Key: "ok", Value: 1.0},
	}
}

// handleDelete 处理 delete 命令：{delete: <coll>, deletes: [{q, limit}]}。
func (s *Server) handleDelete(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	arr, ok := toArray(lookup(ctx.command, "deletes"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "deletes 必须是数组"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	total := 0
	for _, item := range arr {
		spec, ok := toBSONM(item)
		if !ok {
			return errorResponse(errs.New(errs.CodeBadValue, "删除项格式非法"))
		}
		q, _ := toBSONM(spec["q"])
		// limit=0 表示删除全部匹配，limit=1 表示只删一条（MongoDB 约定）。
		limit := intFromCommand(spec["limit"])

		var n int
		var err error
		if limit == 1 {
			n, err = collection.DeleteOne(q)
		} else {
			n, err = collection.DeleteMany(q)
		}
		if err != nil {
			return errorResponse(err)
		}
		total += n
	}
	return bson.D{{Key: "n", Value: int32(total)}, {Key: "ok", Value: 1.0}}
}

// handleCount 处理 count 命令：{count: <coll>, query: {...}}。
func (s *Server) handleCount(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	filter, _ := toBSONM(lookup(ctx.command, "query"))
	collection := ctx.engine.Collection(ctx.namespace(collName))
	n, err := collection.Count(filter)
	if err != nil {
		return errorResponse(err)
	}
	return bson.D{{Key: "n", Value: int32(n)}, {Key: "ok", Value: 1.0}}
}

// intFromCommand 从命令值中提取整数，兼容 int32/int64/float64/int。
func intFromCommand(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}
