// Package engine 的范围索引（range index）测试。
//
// 覆盖：
//   - $gt/$gte/$lt/$lte 单边与双边区间的范围命中；
//   - 范围命中经 Explain 报告为 IXSCAN 且 docsExamined 小于全表；
//   - 范围查询结果与全表扫描一致（正确性）；
//   - 复合索引不启用范围命中（回退 COLLSCAN）；
//   - extractRange / rangeBound.contains 的单元行为。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// seedRangeDocs 插入 age=10,20,30,40,50 的 5 条文档并对 age 建索引。
func seedRangeDocs(t *testing.T) *Collection {
	t.Helper()
	coll := newTestCollection(t)
	for _, age := range []int{10, 20, 30, 40, 50} {
		if _, err := coll.InsertOne(bson.M{"age": age}); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}
	if err := coll.CreateIndex("age_1", []IndexKey{{Field: "age", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	return coll
}

// TestRangeIndexGte 验证 $gte 范围命中并返回正确结果。
func TestRangeIndexGte(t *testing.T) {
	coll := seedRangeDocs(t)
	docs, err := coll.Find(bson.M{"age": bson.M{"$gte": 30}}, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(docs) != 3 {
		t.Errorf("期望 3 条（30/40/50），实际 %d", len(docs))
	}
}

// TestRangeIndexBetween 验证双边区间 $gt + $lte。
func TestRangeIndexBetween(t *testing.T) {
	coll := seedRangeDocs(t)
	docs, err := coll.Find(bson.M{"age": bson.M{"$gt": 10, "$lte": 40}}, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	// (10, 40] => 20/30/40
	if len(docs) != 3 {
		t.Errorf("期望 3 条（20/30/40），实际 %d", len(docs))
	}
}

// TestRangeIndexExplainIXScan 验证范围查询经 Explain 报告为 IXSCAN 且只检查候选文档。
func TestRangeIndexExplainIXScan(t *testing.T) {
	coll := seedRangeDocs(t)
	plan, err := coll.Explain(bson.M{"age": bson.M{"$gte": 40}})
	if err != nil {
		t.Fatalf("Explain 失败: %v", err)
	}
	if plan.Stage != StageIXScan {
		t.Fatalf("期望 IXSCAN，实际 %s", plan.Stage)
	}
	if plan.IndexName != "age_1" {
		t.Errorf("期望命中 age_1，实际 %q", plan.IndexName)
	}
	// 命中 40/50 两条候选，而非全表 5 条。
	if plan.DocsExamined != 2 {
		t.Errorf("期望 DocsExamined=2（索引候选），实际 %d", plan.DocsExamined)
	}
	if plan.NReturned != 2 {
		t.Errorf("期望 NReturned=2，实际 %d", plan.NReturned)
	}
}

// TestRangeIndexConsistentWithScan 验证有/无索引的范围查询结果一致。
func TestRangeIndexConsistentWithScan(t *testing.T) {
	// 带索引集合。
	indexed := seedRangeDocs(t)
	// 无索引集合，相同数据。
	plain := newTestCollection(t)
	for _, age := range []int{10, 20, 30, 40, 50} {
		if _, err := plain.InsertOne(bson.M{"age": age}); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}

	filter := bson.M{"age": bson.M{"$lt": 35}}
	a, _ := indexed.Find(filter, 0)
	b, _ := plain.Find(filter, 0)
	if len(a) != len(b) || len(a) != 3 {
		t.Errorf("索引与全表结果应一致且为 3 条：indexed=%d plain=%d", len(a), len(b))
	}
}

// TestRangeIndexCompoundNotUsed 验证复合索引不启用范围命中（回退 COLLSCAN）。
func TestRangeIndexCompoundNotUsed(t *testing.T) {
	coll := newTestCollection(t)
	for i := 0; i < 3; i++ {
		if _, err := coll.InsertOne(bson.M{"a": i, "b": i}); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}
	if err := coll.CreateIndex("a_1_b_1", []IndexKey{{Field: "a", Order: 1}, {Field: "b", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	plan, err := coll.Explain(bson.M{"a": bson.M{"$gte": 1}})
	if err != nil {
		t.Fatalf("Explain 失败: %v", err)
	}
	if plan.Stage != StageCollScan {
		t.Errorf("复合索引不应用于单字段范围命中，期望 COLLSCAN，实际 %s", plan.Stage)
	}
}

// TestExtractRange 单元验证范围谓词解析。
func TestExtractRange(t *testing.T) {
	// 纯范围操作符：命中。
	if _, ok := extractRange(bson.M{"$gte": 1, "$lt": 10}); !ok {
		t.Error("纯范围操作符应命中")
	}
	// 含等值：不适用。
	if _, ok := extractRange(bson.M{"$eq": 1}); ok {
		t.Error("$eq 不应作为范围命中")
	}
	// 含其他操作符：不适用。
	if _, ok := extractRange(bson.M{"$gte": 1, "$ne": 5}); ok {
		t.Error("含 $ne 不应作为范围命中")
	}
	// 字面量：不适用。
	if _, ok := extractRange(5); ok {
		t.Error("字面量不应作为范围命中")
	}
}

// TestRangeBoundContains 单元验证区间包含判定的开闭边界。
func TestRangeBoundContains(t *testing.T) {
	rb, ok := extractRange(bson.M{"$gt": 10, "$lte": 20})
	if !ok {
		t.Fatal("应成功解析范围")
	}
	cases := []struct {
		v    int
		want bool
	}{
		{10, false}, // 开下界，排除
		{11, true},
		{20, true},  // 闭上界，包含
		{21, false}, // 超上界
	}
	for _, c := range cases {
		if got := rb.contains(c.v); got != c.want {
			t.Errorf("contains(%d)=%v，期望 %v", c.v, got, c.want)
		}
	}
}
