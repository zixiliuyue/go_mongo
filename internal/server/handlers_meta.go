// Package server 的运维与元数据命令处理器。
//
// 这些命令让 mongosh / Compass 等工具能够浏览数据库结构、查看运行状态，
// 显著提升可观测性与可用性：
//   - listDatabases:   列出所有数据库及其大小
//   - listCollections: 列出指定库下的集合
//   - dbStats:         数据库级统计（集合数、文档数、总大小）
//   - collStats:       集合级统计（文档数、大小）
//   - serverStatus:    服务器运行指标（操作计数、延迟分位数）
//   - create:          创建集合（本实现为惰性创建，返回成功）
//   - drop:            删除集合（清除文档与索引）
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// handleListDatabases 处理 listDatabases：聚合各库文档大小，返回 databases 数组。
func (s *Server) handleListDatabases(ctx *commandContext) bson.D {
	nss, err := ctx.engine.Namespaces()
	if err != nil {
		return errorResponse(err)
	}
	// 按数据库聚合大小。
	sizeByDB := map[string]int{}
	var order []string
	for _, ns := range nss {
		if _, ok := sizeByDB[ns.DB]; !ok {
			order = append(order, ns.DB)
		}
		sizeByDB[ns.DB] += ns.Size
	}

	dbs := bson.A{}
	total := 0
	for _, db := range order {
		size := sizeByDB[db]
		total += size
		dbs = append(dbs, bson.D{
			{Key: "name", Value: db},
			{Key: "sizeOnDisk", Value: int64(size)},
			{Key: "empty", Value: size == 0},
		})
	}
	return bson.D{
		{Key: "databases", Value: dbs},
		{Key: "totalSize", Value: int64(total)},
		{Key: "ok", Value: 1.0},
	}
}

// handleListCollections 处理 listCollections：返回当前库下的集合定义。
func (s *Server) handleListCollections(ctx *commandContext) bson.D {
	nss, err := ctx.engine.Namespaces()
	if err != nil {
		return errorResponse(err)
	}
	batch := bson.A{}
	for _, ns := range nss {
		if ns.DB != ctx.dbName {
			continue
		}
		batch = append(batch, bson.D{
			{Key: "name", Value: ns.Collection},
			{Key: "type", Value: "collection"},
		})
	}
	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: int64(0)},
			{Key: "ns", Value: ctx.dbName + ".$cmd.listCollections"},
			{Key: "firstBatch", Value: batch},
		}},
		{Key: "ok", Value: 1.0},
	}
}

// handleDBStats 处理 dbStats：返回当前库的集合数、文档数与总大小。
func (s *Server) handleDBStats(ctx *commandContext) bson.D {
	nss, err := ctx.engine.Namespaces()
	if err != nil {
		return errorResponse(err)
	}
	collections, objects, dataSize := 0, 0, 0
	for _, ns := range nss {
		if ns.DB != ctx.dbName {
			continue
		}
		collections++
		objects += ns.Count
		dataSize += ns.Size
	}
	return bson.D{
		{Key: "db", Value: ctx.dbName},
		{Key: "collections", Value: int32(collections)},
		{Key: "objects", Value: int32(objects)},
		{Key: "dataSize", Value: int64(dataSize)},
		{Key: "ok", Value: 1.0},
	}
}

// handleCollStats 处理 collStats：返回指定集合的文档数与大小。
func (s *Server) handleCollStats(ctx *commandContext) bson.D {
	collName, _ := lookup(ctx.command, "collStats").(string)
	if collName == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "collStats 需要集合名"))
	}
	target := ctx.namespace(collName)
	nss, err := ctx.engine.Namespaces()
	if err != nil {
		return errorResponse(err)
	}
	var stat engine.NamespaceStat
	for _, ns := range nss {
		if ns.Namespace == target {
			stat = ns
			break
		}
	}
	return bson.D{
		{Key: "ns", Value: target},
		{Key: "count", Value: int32(stat.Count)},
		{Key: "size", Value: int64(stat.Size)},
		{Key: "ok", Value: 1.0},
	}
}

// handleServerStatus 处理 serverStatus：暴露操作计数与延迟分位数等运行指标。
func (s *Server) handleServerStatus(ctx *commandContext) bson.D {
	snap := s.engine.Metrics().Snapshot()
	return bson.D{
		{Key: "host", Value: "godb"},
		{Key: "version", Value: "6.0.0-godb"},
		{Key: "opcounters", Value: bson.D{
			{Key: "insert", Value: snap.InsertCount},
			{Key: "query", Value: snap.FindCount},
			{Key: "update", Value: snap.UpdateCount},
			{Key: "delete", Value: snap.DeleteCount},
		}},
		{Key: "metrics", Value: bson.D{
			{Key: "totalOps", Value: snap.TotalOps},
			{Key: "errors", Value: snap.ErrorCount},
			{Key: "avgLatencyMicros", Value: snap.AvgLatency.Microseconds()},
			{Key: "p50LatencyMicros", Value: snap.P50Latency.Microseconds()},
			{Key: "p99LatencyMicros", Value: snap.P99Latency.Microseconds()},
		}},
		{Key: "ok", Value: 1.0},
	}
}

// handleCreate 处理 create：本引擎集合为惰性创建（首次写入即存在），此处返回成功。
func (s *Server) handleCreate(ctx *commandContext) bson.D {
	collName, _ := lookup(ctx.command, "create").(string)
	if collName == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "create 需要集合名"))
	}
	return okResponse()
}

// handleDrop 处理 drop：删除集合的全部文档与索引。
func (s *Server) handleDrop(ctx *commandContext) bson.D {
	collName, _ := lookup(ctx.command, "drop").(string)
	if collName == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "drop 需要集合名"))
	}
	collection := ctx.engine.Collection(ctx.namespace(collName))
	if _, err := collection.DropCollection(); err != nil {
		return errorResponse(err)
	}
	return bson.D{
		{Key: "ns", Value: ctx.namespace(collName)},
		{Key: "ok", Value: 1.0},
	}
}
