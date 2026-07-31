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
	"fmt"
	"strings"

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

	// verbosity 控制响应详略：queryPlanner / executionStats / allPlansExecution。
	// 缺省为 allPlansExecution（返回全部信息），与 MongoDB 默认对齐。
	verbosity, _ := lookup(ctx.command, "verbosity").(string)
	if verbosity == "" {
		verbosity = verbosityAllPlans
	}

	innerName, collName := explainInnerCommand(inner)
	switch innerName {
	case "find":
		return s.explainFind(ctx, collName, inner, verbosity)
	case "count":
		// count 与 find 共用过滤条件字段名 query，语义等价于 find 的计划。
		return s.explainCount(ctx, collName, inner, verbosity)
	default:
		return errorResponse(errs.Newf(errs.CodeBadValue, "explain 暂不支持的内层命令: %s", innerName))
	}
}

// explain 的三种 verbosity 模式（与 MongoDB 对齐）。
const (
	verbosityQueryPlanner = "queryPlanner"      // 仅返回 queryPlanner，不执行查询
	verbosityExecStats    = "executionStats"    // 额外返回 executionStats
	verbosityAllPlans     = "allPlansExecution" // 额外返回 allPlansExecution
)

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

// explainFind 为 find 查询生成执行计划响应（支持 filter + sort + projection）。
func (s *Server) explainFind(ctx *commandContext, collName string, inner bson.M, verbosity string) bson.D {
	filter, ok := toBSONM(inner["filter"])
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "filter 必须是文档"))
	}
	sortFields, err := parseSort(inner["sort"])
	if err != nil {
		return errorResponse(err)
	}
	// 是否含投影：影响计划树是否包含 PROJECTION 阶段。
	proj, _ := toBSONM(inner["projection"])
	hasProjection := len(proj) > 0
	return s.explainWithFilterProj(ctx, collName, filter, sortFields, hasProjection, verbosity)
}

// explainCount 为 count 查询生成执行计划响应（过滤条件取 query 字段）。
func (s *Server) explainCount(ctx *commandContext, collName string, inner bson.M, verbosity string) bson.D {
	filter, ok := toBSONM(inner["query"])
	if !ok {
		return errorResponse(errs.New(errs.CodeBadValue, "query 必须是文档"))
	}
	return s.explainWithFilterProj(ctx, collName, filter, nil, false, verbosity)
}

// explainWithFilterProj 调用引擎生成查询计划并按 verbosity 组装 explain 响应。
func (s *Server) explainWithFilterProj(ctx *commandContext, collName string, filter bson.M, sortFields []engine.SortField, hasProjection bool, verbosity string) bson.D {
	ns := ctx.namespace(collName)
	collection := ctx.engine.Collection(ns)
	plan, err := collection.ExplainWithSort(filter, sortFields)
	if err != nil {
		return errorResponse(err)
	}
	plan.HasProjection = hasProjection
	return explainResponse(ns, plan, verbosity)
}

// explainResponse 将引擎的 QueryPlan 按 verbosity 转换为 MongoDB explain 兼容响应。
//
// 结构分层：
//   - queryPlanner:        始终返回；winningPlan.stage = COLLSCAN / IXSCAN；
//   - executionStats:      verbosity >= executionStats 时返回执行统计；
//   - allPlansExecution:   verbosity == allPlansExecution 时返回候选计划执行详情。
func explainResponse(ns string, plan *engine.QueryPlan, verbosity string) bson.D {
	resp := bson.D{
		{Key: "queryPlanner", Value: queryPlannerDoc(ns, plan)},
	}

	if verbosity == verbosityExecStats || verbosity == verbosityAllPlans {
		resp = append(resp, bson.E{Key: "executionStats", Value: executionStatsDoc(plan)})
	}
	if verbosity == verbosityAllPlans {
		// 本引擎每次仅产出一个胜出计划，allPlansExecution 返回其单元素执行详情。
		resp = append(resp, bson.E{Key: "allPlansExecution", Value: bson.A{executionStatsDoc(plan)}})
	}

	resp = append(resp, bson.E{Key: "ok", Value: 1.0})
	return resp
}

// queryPlannerDoc 组装 queryPlanner 段。
//
// winningPlan 采用嵌套的算子树（每个算子含 stage 与 inputStage 子算子），
// 完整呈现数据流经的算子链（如 PROJECTION→SORT→FILTER→FETCH→IXSCAN），
// 并附带 planTreeText 便于人读。
func queryPlannerDoc(ns string, plan *engine.QueryPlan) bson.D {
	tree := plan.BuildPlanTree()
	return bson.D{
		{Key: "namespace", Value: ns},
		{Key: "winningPlan", Value: planNodeDoc(tree)},
		{Key: "planTreeText", Value: renderPlanTree(tree)},
		{Key: "sortInMemory", Value: plan.SortInMemory},
		{Key: "rejectedPlans", Value: bson.A{}},
	}
}

// planNodeDoc 递归地把计划树节点转换为嵌套的 explain 文档（含 inputStage）。
func planNodeDoc(node *engine.PlanNode) bson.D {
	if node == nil {
		return nil
	}
	doc := bson.D{
		{Key: "stage", Value: node.Stage},
		{Key: "estRows", Value: int32(node.EstRows)},
		{Key: "actualRows", Value: int32(node.ActualRows)},
	}
	// 合并该算子的附加信息（如 indexName/keyPattern）。
	for _, e := range node.Detail {
		doc = append(doc, e)
	}
	if node.Input != nil {
		doc = append(doc, bson.E{Key: "inputStage", Value: planNodeDoc(node.Input)})
	}
	return doc
}

// renderPlanTree 把计划树渲染为缩进多行文本，直观展示算子层级与代价：
//
//	PROJECTION  (est=2, actual=2)
//	  SORT  (est=2, actual=2)
//	    FILTER  (est=5, actual=2)
//	      FETCH  (est=5, actual=5)
//	        IXSCAN  (est=5, actual=5) indexName=idx_age
func renderPlanTree(node *engine.PlanNode) string {
	var b strings.Builder
	depth := 0
	for n := node; n != nil; n = n.Input {
		if depth > 0 {
			b.WriteString("\n")
		}
		b.WriteString(strings.Repeat("  ", depth))
		b.WriteString(n.Stage)
		b.WriteString(fmt.Sprintf("  (est=%d, actual=%d)", n.EstRows, n.ActualRows))
		// 附带索引名（若有）便于快速识别命中的索引。
		for _, e := range n.Detail {
			if e.Key == "indexName" {
				if s, _ := e.Value.(string); s != "" {
					b.WriteString(" indexName=" + s)
				}
			}
		}
		depth++
	}
	return b.String()
}

// executionStatsDoc 组装 executionStats 段。
func executionStatsDoc(plan *engine.QueryPlan) bson.D {
	return bson.D{
		{Key: "nReturned", Value: int32(plan.NReturned)},
		{Key: "totalKeysExamined", Value: int32(plan.KeysExamined)},
		{Key: "totalDocsExamined", Value: int32(plan.DocsExamined)},
		{Key: "executionTimeMicros", Value: plan.ExecMicros},
	}
}
