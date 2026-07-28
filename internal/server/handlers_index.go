// Package server 的索引管理命令处理器。
//
// 实现 MongoDB 兼容的索引管理命令：
//   - createIndexes: {createIndexes: <coll>, indexes: [{key: {f:1}, name: "..."}]}
//   - listIndexes:   {listIndexes: <coll>} -> cursor.firstBatch 返回索引定义
//   - dropIndexes:   {dropIndexes: <coll>, index: "<name>"|"*"}
//
// 索引 key 规格中的字段顺序需保留（复合索引按序取值），因此这里优先按 bson.D 解析。
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// handleCreateIndexes 处理 createIndexes 命令，逐个创建索引并回填现有文档。
func (s *Server) handleCreateIndexes(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	arr, ok := toArray(lookup(ctx.command, "indexes"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "indexes 必须是数组"))
	}

	collection := ctx.engine.Collection(ctx.namespace(collName))
	before := len(collection.ListIndexes())

	for _, item := range arr {
		spec, ok := toBSONM(item)
		if !ok {
			return errorResponse(errs.New(errs.CodeBadValue, "索引定义必须是文档"))
		}
		keys, err := parseIndexKeys(spec["key"])
		if err != nil {
			return errorResponse(err)
		}
		name, _ := spec["name"].(string)
		if name == "" {
			name = defaultIndexName(keys)
		}
		// TTL 索引：指定 expireAfterSeconds 时创建 TTL 索引（仅单字段）。
		if exp, isTTL := ttlSeconds(spec["expireAfterSeconds"]); isTTL {
			if len(keys) != 1 {
				return errorResponse(errs.New(errs.CodeBadValue, "TTL 索引仅支持单字段"))
			}
			if err := collection.CreateTTLIndex(name, keys[0], exp); err != nil {
				return errorResponse(err)
			}
			continue
		}
		if err := collection.CreateIndex(name, keys); err != nil {
			return errorResponse(err)
		}
	}

	after := len(collection.ListIndexes())
	// MongoDB 语义：numIndexesBefore/After 用于反映索引数量变化。
	return bson.D{
		{Key: "numIndexesBefore", Value: int32(before)},
		{Key: "numIndexesAfter", Value: int32(after)},
		{Key: "ok", Value: 1.0},
	}
}

// handleListIndexes 处理 listIndexes 命令，以 cursor.firstBatch 返回索引定义。
func (s *Server) handleListIndexes(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	collection := ctx.engine.Collection(ctx.namespace(collName))
	infos := collection.ListIndexes()

	batch := make(bson.A, 0, len(infos))
	for _, info := range infos {
		keyDoc := bson.D{}
		for _, k := range info.Keys {
			keyDoc = append(keyDoc, bson.E{Key: k.Field, Value: int32(k.Order)})
		}
		batch = append(batch, bson.D{
			{Key: "v", Value: int32(2)},
			{Key: "key", Value: keyDoc},
			{Key: "name", Value: info.Name},
		})
		if info.ExpireAfter > 0 {
			// TTL 索引附带 expireAfterSeconds 字段（与 MongoDB 一致）。
			last := batch[len(batch)-1].(bson.D)
			batch[len(batch)-1] = append(last, bson.E{Key: "expireAfterSeconds", Value: int32(info.ExpireAfter)})
		}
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

// handleDropIndexes 处理 dropIndexes 命令。index 为 "*" 时删除该集合全部索引。
func (s *Server) handleDropIndexes(ctx *commandContext) bson.D {
	coll, _ := firstKey(ctx.command)
	collName, _ := lookup(ctx.command, coll).(string)

	collection := ctx.engine.Collection(ctx.namespace(collName))
	idxName, _ := lookup(ctx.command, "index").(string)

	if idxName == "*" {
		for _, info := range collection.ListIndexes() {
			collection.DropIndex(info.Name)
		}
		return bson.D{{Key: "ok", Value: 1.0}}
	}

	if !collection.DropIndex(idxName) {
		return errorResponse(errs.Newf(errs.CodeNamespaceNotFound, "索引不存在: %s", idxName))
	}
	return bson.D{{Key: "ok", Value: 1.0}}
}

// parseIndexKeys 将索引 key 规格（{field: 1|-1, ...}）解析为引擎索引字段列表。
// 优先保留 bson.D 的字段顺序，以正确支持复合索引。
func parseIndexKeys(v any) ([]engine.IndexKey, error) {
	var keys []engine.IndexKey
	switch spec := v.(type) {
	case bson.D:
		for _, e := range spec {
			keys = append(keys, engine.IndexKey{Field: e.Key, Order: normalizeOrder(e.Value)})
		}
	case bson.M:
		for k, val := range spec {
			keys = append(keys, engine.IndexKey{Field: k, Order: normalizeOrder(val)})
		}
	default:
		return nil, errs.New(errs.CodeBadValue, "索引 key 必须是文档")
	}
	if len(keys) == 0 {
		return nil, errs.New(errs.CodeBadValue, "索引 key 不能为空")
	}
	return keys, nil
}

// normalizeOrder 将索引方向归一化为 1 或 -1，非负值一律视为升序。
func normalizeOrder(v any) int {
	if intFromCommand(v) < 0 {
		return -1
	}
	return 1
}

// defaultIndexName 按 MongoDB 约定由字段与方向拼接默认索引名，形如 "a_1_b_-1"。
func defaultIndexName(keys []engine.IndexKey) string {
	name := ""
	for i, k := range keys {
		if i > 0 {
			name += "_"
		}
		name += k.Field
		if k.Order < 0 {
			name += "_-1"
		} else {
			name += "_1"
		}
	}
	return name
}

// ttlSeconds 从 expireAfterSeconds 字段提取过期秒数（正整数），返回值与是否合法。
func ttlSeconds(v any) (int, bool) {
	n := intFromCommand(v)
	if n <= 0 {
		return 0, false
	}
	return n, true
}
