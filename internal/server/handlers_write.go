// Package server 的复合写命令处理器：findAndModify 与 bulkWrite。
//
// 这两个命令在协议层解析参数、调用引擎层的原子复合写实现，并按 MongoDB 约定
// 组装响应（findAndModify 返回 lastErrorObject/value；bulkWrite 返回各类计数）。
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// handleFindAndModify 处理 findAndModify 命令：
// {findAndModify: <coll>, query, sort, update, new, upsert, fields, remove}。
func (s *Server) handleFindAndModify(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	if collName == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "缺少集合名"))
	}

	query, ok := toBSONM(lookup(ctx.command, "query"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "query 必须是文档"))
	}
	sortFields, err := parseSort(lookup(ctx.command, "sort"))
	if err != nil {
		return errorResponse(err)
	}
	fields, ok := toBSONM(lookup(ctx.command, "fields"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "fields 必须是文档"))
	}

	opts := engine.FindAndModifyOptions{
		Query:  query,
		Sort:   sortFields,
		Remove: boolFromCommand(lookup(ctx.command, "remove")),
		New:    boolFromCommand(lookup(ctx.command, "new")),
		Upsert: boolFromCommand(lookup(ctx.command, "upsert")),
		Fields: fields,
	}
	// remove=true 时不解析 update；否则 update 必须是文档。
	if !opts.Remove {
		update, ok := toBSONM(lookup(ctx.command, "update"))
		if !ok || lookup(ctx.command, "update") == nil {
			return errorResponse(errs.New(errs.CodeBadValue, "update 必须是文档"))
		}
		opts.Update = update
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	res, err := collection.FindAndModify(opts)
	if err != nil {
		return errorResponse(err)
	}

	// lastErrorObject：updatedExisting 与 upserted（若发生 upsert）。
	lastError := bson.D{
		{Key: "n", Value: int32(famAffected(res))},
		{Key: "updatedExisting", Value: res.UpdatedExisting},
	}
	if res.Upserted != nil {
		lastError = append(lastError, bson.E{Key: "upserted", Value: res.Upserted})
	}

	// value：未命中时为 null。
	var value any
	if res.Value != nil {
		value = res.Value
	}
	return bson.D{
		{Key: "lastErrorObject", Value: lastError},
		{Key: "value", Value: value},
		{Key: "ok", Value: 1.0},
	}
}

// famAffected 计算 findAndModify 的受影响文档数（命中或 upsert 记 1，否则 0）。
func famAffected(res engine.FindAndModifyResult) int {
	if res.UpdatedExisting || res.Upserted != nil {
		return 1
	}
	if res.Value != nil { // remove 命中
		return 1
	}
	return 0
}

// handleBulkWrite 处理 bulkWrite 命令：
// {bulkWrite: <coll>, ops: [ {insertOne|updateOne|updateMany|deleteOne|deleteMany|replaceOne: {...}} ], ordered}。
//
// 说明：MongoDB 官方驱动会把 bulkWrite 拆分为底层 insert/update/delete 命令，
// 这里额外提供一个聚合命令入口，便于以单命令表达混合批量写，参数结构对齐驱动的
// WriteModel（每个元素为单键文档）。
func (s *Server) handleBulkWrite(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)
	if collName == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "缺少集合名"))
	}

	arr, ok := toArray(lookup(ctx.command, "ops"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "ops 必须是数组"))
	}
	// ordered 默认为 true。
	ordered := true
	if v := lookup(ctx.command, "ordered"); v != nil {
		ordered = boolFromCommand(v)
	}

	ops, err := parseBulkOps(arr)
	if err != nil {
		return errorResponse(err)
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	res, err := collection.BulkWrite(ops, ordered)
	if err != nil {
		// 有序模式遇错：返回错误响应，并带上已完成的计数供排查。
		resp := bulkResultDoc(res)
		resp = append(resp,
			bson.E{Key: "ok", Value: 0.0},
			bson.E{Key: "errmsg", Value: err.Error()},
			bson.E{Key: "code", Value: int32(errs.CodeOf(err))},
			bson.E{Key: "codeName", Value: codeName(errs.CodeOf(err))},
		)
		return resp
	}

	resp := bulkResultDoc(res)
	resp = append(resp, bson.E{Key: "ok", Value: 1.0})
	return resp
}

// bulkResultDoc 将 BulkWriteResult 组装为响应字段（不含 ok）。
func bulkResultDoc(res engine.BulkWriteResult) bson.D {
	upsertedArr := bson.A{}
	for idx, id := range res.UpsertedIDs {
		upsertedArr = append(upsertedArr, bson.D{
			{Key: "index", Value: int32(idx)},
			{Key: "_id", Value: id},
		})
	}
	doc := bson.D{
		{Key: "insertedCount", Value: int32(res.InsertedCount)},
		{Key: "matchedCount", Value: int32(res.MatchedCount)},
		{Key: "modifiedCount", Value: int32(res.ModifiedCount)},
		{Key: "deletedCount", Value: int32(res.DeletedCount)},
		{Key: "upsertedCount", Value: int32(res.UpsertedCount)},
		{Key: "upserted", Value: upsertedArr},
	}
	if len(res.WriteErrors) > 0 {
		writeErrs := bson.A{}
		for _, we := range res.WriteErrors {
			writeErrs = append(writeErrs, bson.D{
				{Key: "index", Value: int32(we.Index)},
				{Key: "code", Value: int32(we.Code)},
				{Key: "errmsg", Value: we.Message},
			})
		}
		doc = append(doc, bson.E{Key: "writeErrors", Value: writeErrs})
	}
	return doc
}

// parseBulkOps 将命令中的 ops 数组解析为引擎层的 BulkOp 列表。
// 每个元素是单键文档，键名标识操作类型，值为该操作的参数文档。
func parseBulkOps(arr []any) ([]engine.BulkOp, error) {
	ops := make([]engine.BulkOp, 0, len(arr))
	for _, item := range arr {
		spec, ok := toBSONM(item)
		if !ok || len(spec) != 1 {
			return nil, errs.New(errs.CodeBadValue, "每个 bulkWrite 操作必须是单键文档")
		}
		var opName string
		var opArgAny any
		for k, v := range spec {
			opName, opArgAny = k, v
		}
		opArg, ok := toBSONM(opArgAny)
		if !ok {
			return nil, errs.Newf(errs.CodeBadValue, "%s 的参数必须是文档", opName)
		}
		op, err := parseBulkOp(opName, opArg)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// parseBulkOp 解析单个批量写操作。
func parseBulkOp(name string, arg bson.M) (engine.BulkOp, error) {
	switch name {
	case "insertOne":
		doc, _ := toBSONM(arg["document"])
		if arg["document"] == nil {
			return engine.BulkOp{}, errs.New(errs.CodeBadValue, "insertOne 缺少 document")
		}
		return engine.BulkOp{Type: engine.BulkInsertOne, Document: doc}, nil
	case "updateOne", "updateMany":
		filter, _ := toBSONM(arg["filter"])
		update, ok := toBSONM(arg["update"])
		if !ok || arg["update"] == nil {
			return engine.BulkOp{}, errs.Newf(errs.CodeBadValue, "%s 缺少 update", name)
		}
		t := engine.BulkUpdateOne
		if name == "updateMany" {
			t = engine.BulkUpdateMany
		}
		return engine.BulkOp{Type: t, Filter: filter, Update: update, Upsert: boolFromCommand(arg["upsert"])}, nil
	case "replaceOne":
		filter, _ := toBSONM(arg["filter"])
		replacement, ok := toBSONM(arg["replacement"])
		if !ok || arg["replacement"] == nil {
			return engine.BulkOp{}, errs.New(errs.CodeBadValue, "replaceOne 缺少 replacement")
		}
		return engine.BulkOp{Type: engine.BulkReplaceOne, Filter: filter, Replacement: replacement, Upsert: boolFromCommand(arg["upsert"])}, nil
	case "deleteOne":
		filter, _ := toBSONM(arg["filter"])
		return engine.BulkOp{Type: engine.BulkDeleteOne, Filter: filter}, nil
	case "deleteMany":
		filter, _ := toBSONM(arg["filter"])
		return engine.BulkOp{Type: engine.BulkDeleteMany, Filter: filter}, nil
	default:
		return engine.BulkOp{}, errs.Newf(errs.CodeBadValue, "不支持的 bulkWrite 操作: %s", name)
	}
}

// boolFromCommand 从命令值中提取布尔，兼容 bool 与数字（非零为真）。
func boolFromCommand(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case int:
		return b != 0
	case int32:
		return b != 0
	case int64:
		return b != 0
	case float64:
		return b != 0
	default:
		return false
	}
}
