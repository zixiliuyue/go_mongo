// Package server 的 explain 命令处理器。
//
// explain 用于说明一条查询命令将“如何被执行”，而不真正返回结果文档。
// MongoDB 的 explain 以被包裹命令的形式下发：
//
//	{explain: {find: <coll>, filter: {...}}, verbosity: "...", $db: <db>}
//
// 本实现聚焦最常用的 find 查询计划：报告是否命中二级索引（IXSCAN）还是
// 全集合扫描（COLLSCAN），并给出 keysExamined / docsExamined / nReturned
// 等执行统计，响应结构对齐 MongoDB explain 的关键字段，便于工具解读。
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// handleExplain 处理 explain 命令，解析被包裹的内层命令并生成查询计划响应。
func (s *Server) handleExplain(ctx *commandContext) bson.D {
	inner, ok := toBSONM(lookup(ctx.command, "explain"))
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "explain 的值必须是命令文档"))
	}

	innerName, collName := explainInnerCommand(inner)
	switch innerName {
	case "find":
		return s.explainFind(ctx, collName, inner)
	case "count":
		// count 与 find 共用过滤条件字段名 query，语义等价于 find 的计划。
		return s.explainCount(ctx, collName, inner)
	default:
		return errorResponse(errs.Newf(errs.CodeBadValue, "explain 暂不支持的内层命令: %s", innerName))
	}
}

// explainInnerCommand 从被包裹命令文档中提取命令名与集合名。
// MongoDB 约定命令文档首键即命令名，其值为集合名。
func explainInnerCommand(inner bson.M) (name, coll string) {
	for _, k := range []string{"find", "count", "aggregate"} {
		if v, ok := inner[k]; ok {
			c, _ := v.(string)
			return k, c
		}
	}
	return "", ""
}

// explainFind 为 find 查询生成执行计划响应。
func (s *Server) explainFind(ctx *commandContext, collName string, inner bson.M) bson.D {
	filter, ok := toBSONM(inner["filter"])
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "filter 必须是文档"))
	}
	return s.explainWithFilter(ctx, collName, filter)
}

// explainCount 为 count 查询生成执行计划响应（过滤条件取 query 字段）。
func (s *Server) explainCount(ctx *commandContext, collName string, inner bson.M) bson.D {
	filter, ok := toBSONM(inner["query"])
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "query 必须是文档"))
	}
	return s.explainWithFilter(ctx, collName, filter)
}

// explainWithFilter 调用引擎生成查询计划并组装 MongoDB 风格的 explain 响应。
func (s *Server) explainWithFilter(ctx *commandContext, collName string, filter bson.M) bson.D {
	ns := ctx.namespace(collName)
	collection := ctx.engine.Collection(ns)
	plan, err := collection.Explain(filter)
	if err != nil {
		return errorResponse(err)
	}
	return explainResponse(ns, plan)
}

// explainResponse 将引擎的 QueryPlan 转换为 MongoDB explain 兼容的响应文档。
//
// 关键结构：
//   - queryPlanner.winningPlan.stage:  COLLSCAN / IXSCAN；
//   - executionStats:                  nReturned / totalKeysExamined / totalDocsExamined。
func explainResponse(ns string, plan *engine.QueryPlan) bson.D {
	winningPlan := bson.D{{Key: "stage", Value: plan.Stage}}
	if plan.Stage == engine.StageIXScan {
		winningPlan = append(winningPlan,
			bson.E{Key: "indexName", Value: plan.IndexName},
			bson.E{Key: "keyPattern", Value: indexKeyPattern(plan.IndexKeys)},
		)
	}

	return bson.D{
		{Key: "queryPlanner", Value: bson.D{
			{Key: "namespace", Value: ns},
			{Key: "winningPlan", Value: winningPlan},
			{Key: "rejectedPlans", Value: bson.A{}},
		}},
		{Key: "executionStats", Value: bson.D{
			{Key: "nReturned", Value: int32(plan.NReturned)},
			{Key: "totalKeysExamined", Value: int32(plan.KeysExamined)},
			{Key: "totalDocsExamined", Value: int32(plan.DocsExamined)},
			{Key: "executionTimeMicros", Value: plan.ExecMicros},
		}},
		{Key: "ok", Value: 1.0},
	}
}

// indexKeyPattern 将索引字段定义还原为 {field: 1|-1} 形式的 keyPattern。
func indexKeyPattern(keys []engine.IndexKey) bson.D {
	pattern := bson.D{}
	for _, k := range keys {
		pattern = append(pattern, bson.E{Key: k.Field, Value: int32(k.Order)})
	}
	return pattern
}
