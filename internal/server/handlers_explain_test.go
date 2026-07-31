// Package server 的 explain 命令测试。
//
// 覆盖：
//   - 无索引时 find 计划为 COLLSCAN，统计 docsExamined/nReturned；
//   - 命中等值二级索引时计划为 IXSCAN，返回索引名与 keyPattern；
//   - count 命令的 explain；
//   - 非法参数与不支持的内层命令的错误响应。
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// seedExplainDocs 向 t.c 集合插入若干文档，供 explain 测试使用。
func seedExplainDocs(s *Server) {
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{
			bson.D{{Key: "city", Value: "bj"}, {Key: "age", Value: 30}},
			bson.D{{Key: "city", Value: "bj"}, {Key: "age", Value: 40}},
			bson.D{{Key: "city", Value: "sh"}, {Key: "age", Value: 50}},
		}},
	})
}

// explainFindCmd 构造对 find 的 explain 命令。
func explainFindCmd(coll string, filter bson.D) bson.D {
	return bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "find", Value: coll},
			{Key: "filter", Value: filter},
		}},
		{Key: "$db", Value: "t"},
	}
}

// planStage 从 explain 响应中取计划树的“叶子扫描阶段”（COLLSCAN / IXSCAN）。
// winningPlan 现为嵌套算子树，叶子即最底层的 inputStage。
func planStage(t *testing.T, resp bson.D) string {
	t.Helper()
	qp, ok := respValue(resp, "queryPlanner").(bson.D)
	if !ok {
		t.Fatalf("响应缺少 queryPlanner: %+v", resp)
	}
	node, _ := respValue(qp, "winningPlan").(bson.D)
	// 沿 inputStage 下降到叶子。
	for {
		next, ok := respValue(node, "inputStage").(bson.D)
		if !ok {
			break
		}
		node = next
	}
	stage, _ := respValue(node, "stage").(string)
	return stage
}

// planLeafDetail 返回计划树叶子节点中某字段的值（如 indexName）。
func planLeafDetail(t *testing.T, resp bson.D, key string) any {
	t.Helper()
	qp, _ := respValue(resp, "queryPlanner").(bson.D)
	node, _ := respValue(qp, "winningPlan").(bson.D)
	for {
		next, ok := respValue(node, "inputStage").(bson.D)
		if !ok {
			break
		}
		node = next
	}
	return respValue(node, key)
}

// execStat 从 explain 响应中取 executionStats 下的某整型统计值。
func execStat(t *testing.T, resp bson.D, key string) int32 {
	t.Helper()
	es, ok := respValue(resp, "executionStats").(bson.D)
	if !ok {
		t.Fatalf("响应缺少 executionStats: %+v", resp)
	}
	v, _ := respValue(es, key).(int32)
	return v
}

// TestExplainCollScan 验证无索引时 find 计划为 COLLSCAN 且统计准确。
func TestExplainCollScan(t *testing.T) {
	s := newTestServer(t)
	seedExplainDocs(s)

	resp := s.DispatchCommand(explainFindCmd("c", bson.D{{Key: "city", Value: "bj"}}))
	if respValue(resp, "ok") != 1.0 {
		t.Fatalf("explain 应成功: %+v", resp)
	}
	if stage := planStage(t, resp); stage != "COLLSCAN" {
		t.Errorf("期望 COLLSCAN，实际 %s", stage)
	}
	if n := execStat(t, resp, "nReturned"); n != 2 {
		t.Errorf("期望 nReturned=2，实际 %d", n)
	}
	if d := execStat(t, resp, "totalDocsExamined"); d != 3 {
		t.Errorf("期望 totalDocsExamined=3（全表扫描），实际 %d", d)
	}
}

// TestExplainIXScan 验证命中等值二级索引时计划为 IXSCAN。
func TestExplainIXScan(t *testing.T) {
	s := newTestServer(t)
	seedExplainDocs(s)

	// 为 city 建立等值索引。
	s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "indexes", Value: bson.A{bson.D{
			{Key: "key", Value: bson.D{{Key: "city", Value: 1}}},
			{Key: "name", Value: "city_1"},
		}}},
	})

	resp := s.DispatchCommand(explainFindCmd("c", bson.D{{Key: "city", Value: "bj"}}))
	if stage := planStage(t, resp); stage != "IXSCAN" {
		t.Fatalf("期望 IXSCAN，实际 %s", stage)
	}
	// 命中索引后仅检查候选主键对应文档（2 条），而非全表 3 条。
	if d := execStat(t, resp, "totalDocsExamined"); d != 2 {
		t.Errorf("期望 totalDocsExamined=2（索引候选），实际 %d", d)
	}
	if k := execStat(t, resp, "totalKeysExamined"); k != 2 {
		t.Errorf("期望 totalKeysExamined=2，实际 %d", k)
	}
	if n := execStat(t, resp, "nReturned"); n != 2 {
		t.Errorf("期望 nReturned=2，实际 %d", n)
	}
	// winningPlan 叶子（IXSCAN）应携带命中的索引名。
	if name, _ := planLeafDetail(t, resp, "indexName").(string); name != "city_1" {
		t.Errorf("期望 indexName=city_1，实际 %q", name)
	}
}

// TestExplainCount 验证 count 命令的 explain 使用 query 字段作为过滤条件。
func TestExplainCount(t *testing.T) {
	s := newTestServer(t)
	seedExplainDocs(s)

	resp := s.DispatchCommand(bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "count", Value: "c"},
			{Key: "query", Value: bson.D{{Key: "city", Value: "sh"}}},
		}},
		{Key: "$db", Value: "t"},
	})
	if respValue(resp, "ok") != 1.0 {
		t.Fatalf("count explain 应成功: %+v", resp)
	}
	if n := execStat(t, resp, "nReturned"); n != 1 {
		t.Errorf("期望 nReturned=1，实际 %d", n)
	}
}

// TestExplainBadArguments 覆盖 explain 的非法参数与不支持的内层命令。
func TestExplainBadArguments(t *testing.T) {
	s := newTestServer(t)

	// explain 值非文档。
	if r := s.DispatchCommand(bson.D{{Key: "explain", Value: 1}, {Key: "$db", Value: "t"}}); respValue(r, "ok") != 0.0 {
		t.Error("期望 explain 非文档报错")
	}
	// 不支持的内层命令。
	if r := s.DispatchCommand(bson.D{
		{Key: "explain", Value: bson.D{{Key: "insert", Value: "c"}}},
		{Key: "$db", Value: "t"},
	}); respValue(r, "ok") != 0.0 {
		t.Error("期望不支持的内层命令报错")
	}
}

// explainWithVerbosity 以指定 verbosity 对 c 集合的 city=bj 查询下发 explain。
func explainWithVerbosity(s *Server, verbosity string) bson.D {
	return s.DispatchCommand(bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "find", Value: "c"},
			{Key: "filter", Value: bson.D{{Key: "city", Value: "bj"}}},
		}},
		{Key: "verbosity", Value: verbosity},
		{Key: "$db", Value: "t"},
	})
}

// TestExplainVerbosityQueryPlanner 验证 queryPlanner 模式仅返回 queryPlanner，无 executionStats。
func TestExplainVerbosityQueryPlanner(t *testing.T) {
	s := newTestServer(t)
	seedExplainDocs(s)
	resp := explainWithVerbosity(s, "queryPlanner")
	if respValue(resp, "queryPlanner") == nil {
		t.Error("queryPlanner 模式应包含 queryPlanner")
	}
	if respValue(resp, "executionStats") != nil {
		t.Error("queryPlanner 模式不应包含 executionStats")
	}
	if respValue(resp, "allPlansExecution") != nil {
		t.Error("queryPlanner 模式不应包含 allPlansExecution")
	}
}

// TestExplainVerbosityExecutionStats 验证 executionStats 模式包含统计但无 allPlansExecution。
func TestExplainVerbosityExecutionStats(t *testing.T) {
	s := newTestServer(t)
	seedExplainDocs(s)
	resp := explainWithVerbosity(s, "executionStats")
	if respValue(resp, "executionStats") == nil {
		t.Error("executionStats 模式应包含 executionStats")
	}
	if respValue(resp, "allPlansExecution") != nil {
		t.Error("executionStats 模式不应包含 allPlansExecution")
	}
}

// TestExplainVerbosityAllPlans 验证 allPlansExecution 模式返回全部三段。
func TestExplainVerbosityAllPlans(t *testing.T) {
	s := newTestServer(t)
	seedExplainDocs(s)
	resp := explainWithVerbosity(s, "allPlansExecution")
	if respValue(resp, "queryPlanner") == nil || respValue(resp, "executionStats") == nil {
		t.Error("allPlansExecution 模式应包含 queryPlanner 与 executionStats")
	}
	if respValue(resp, "allPlansExecution") == nil {
		t.Error("allPlansExecution 模式应包含 allPlansExecution")
	}
}

// TestExplainSortInMemory 验证带 sort 的 explain 在命中索引时报告 sortInMemory=false。
func TestExplainSortInMemory(t *testing.T) {
	s := newTestServer(t)
	seedExplainDocs(s)
	// 为 age 建索引。
	s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"}, {Key: "$db", Value: "t"},
		{Key: "indexes", Value: bson.A{bson.D{
			{Key: "key", Value: bson.D{{Key: "age", Value: 1}}},
			{Key: "name", Value: "age_1"},
		}}},
	})
	// 无过滤 + 按 age 排序，应命中索引顺序（免排序）。
	resp := s.DispatchCommand(bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "find", Value: "c"},
			{Key: "filter", Value: bson.D{}},
			{Key: "sort", Value: bson.D{{Key: "age", Value: 1}}},
		}},
		{Key: "$db", Value: "t"},
	})
	qp, _ := respValue(resp, "queryPlanner").(bson.D)
	if sim, _ := respValue(qp, "sortInMemory").(bool); sim {
		t.Error("命中索引顺序时 sortInMemory 应为 false")
	}
}
