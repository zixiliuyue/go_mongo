// Package engine 的计划树构建单元测试。
package engine

import "testing"

// TestBuildPlanTreeCollScan 验证全表扫描的计划树：COLLSCAN 叶子（+FILTER）。
func TestBuildPlanTreeCollScan(t *testing.T) {
	plan := &QueryPlan{
		Stage:        StageCollScan,
		DocsExamined: 100,
		NReturned:    5,
		HasFilter:    true,
	}
	tree := plan.BuildPlanTree()
	// 根应为 FILTER，其输入为 COLLSCAN。
	if tree.Stage != StageFilter {
		t.Fatalf("根应为 FILTER，实际 %s", tree.Stage)
	}
	if tree.ActualRows != 5 {
		t.Fatalf("FILTER 实际行数应为 5，实际 %d", tree.ActualRows)
	}
	if tree.Input == nil || tree.Input.Stage != StageCollScan {
		t.Fatalf("FILTER 输入应为 COLLSCAN，实际 %+v", tree.Input)
	}
	if tree.Input.ActualRows != 100 {
		t.Fatalf("COLLSCAN 扫描行数应为 100，实际 %d", tree.Input.ActualRows)
	}
}

// TestBuildPlanTreeIXScanFull 验证索引扫描 + 回表 + 过滤 + 排序 + 投影的完整树。
func TestBuildPlanTreeIXScanFull(t *testing.T) {
	plan := &QueryPlan{
		Stage:         StageIXScan,
		IndexName:     "idx_age",
		PlanKind:      "RANGE",
		IndexKeys:     []IndexKey{{Field: "age", Order: 1}},
		KeysExamined:  10,
		DocsExamined:  10,
		NReturned:     3,
		HasFilter:     true,
		SortInMemory:  true,
		HasProjection: true,
	}
	tree := plan.BuildPlanTree()

	// 期望自顶向下：PROJECTION → SORT → FILTER → FETCH → IXSCAN。
	wantStages := []string{
		StageProjection, StageSort, StageFilter, StageFetch, StageIXScan,
	}
	i := 0
	for n := tree; n != nil; n = n.Input {
		if i >= len(wantStages) {
			t.Fatalf("计划树层级超出预期: 第 %d 层 %s", i, n.Stage)
		}
		if n.Stage != wantStages[i] {
			t.Fatalf("第 %d 层应为 %s，实际 %s", i, wantStages[i], n.Stage)
		}
		i++
	}
	if i != len(wantStages) {
		t.Fatalf("计划树层级数应为 %d，实际 %d", len(wantStages), i)
	}

	// 叶子 IXSCAN 应带索引名细节。
	leaf := tree
	for leaf.Input != nil {
		leaf = leaf.Input
	}
	found := false
	for _, e := range leaf.Detail {
		if e.Key == "indexName" && e.Value == "idx_age" {
			found = true
		}
	}
	if !found {
		t.Fatalf("IXSCAN 叶子应含 indexName=idx_age，实际 %+v", leaf.Detail)
	}
}

// TestBuildPlanTreeIXScanMinimal 验证仅索引扫描（无过滤/排序/投影）：IXSCAN + FETCH。
func TestBuildPlanTreeIXScanMinimal(t *testing.T) {
	plan := &QueryPlan{
		Stage:        StageIXScan,
		IndexName:    "idx_x",
		KeysExamined: 4,
		DocsExamined: 4,
		NReturned:    4,
	}
	tree := plan.BuildPlanTree()
	if tree.Stage != StageFetch {
		t.Fatalf("根应为 FETCH，实际 %s", tree.Stage)
	}
	if tree.Input == nil || tree.Input.Stage != StageIXScan {
		t.Fatalf("FETCH 输入应为 IXSCAN，实际 %+v", tree.Input)
	}
	if tree.Input.Input != nil {
		t.Fatal("IXSCAN 应为叶子（无输入）")
	}
}
