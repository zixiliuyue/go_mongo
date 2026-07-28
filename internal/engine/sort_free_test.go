// Package engine 的 sort 免排序与范围索引一致性测试。
//
// 覆盖：
//   - FindWith 在命中单字段索引时按索引顺序返回（sort 免排序），结果与全表排序一致；
//   - 降序排序通过索引反向遍历满足；
//   - 有索引与无索引的范围查询结果完全一致（正确性）；
//   - ExplainWithSort 报告 sortInMemory=false（免排序）。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/query"
)

// ageEq 以 BSON 排序规则比较文档 age 字段与期望整数是否相等（规避 int/int32 类型差异）。
func ageEq(doc bson.M, want int) bool {
	return query.CompareValues(doc["age"], want) == 0
}

// seedAges 插入乱序 age 文档并可选建立 age 索引，返回集合。
func seedAges(t *testing.T, withIndex bool) *Collection {
	t.Helper()
	coll := newTestCollection(t)
	// 乱序插入，_id 与 age 对应，便于断言顺序。
	for _, v := range []int{50, 20, 40, 10, 30} {
		if _, err := coll.InsertOne(bson.M{"_id": v, "age": v}); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}
	if withIndex {
		if err := coll.CreateIndex("age_1", []IndexKey{{Field: "age", Order: 1}}); err != nil {
			t.Fatalf("建索引失败: %v", err)
		}
	}
	return coll
}

// TestSortFreeAscending 验证升序排序命中索引顺序，结果正确。
func TestSortFreeAscending(t *testing.T) {
	coll := seedAges(t, true)
	docs, err := coll.FindWith(FindOptions{Sort: []SortField{{Field: "age", Order: 1}}})
	if err != nil {
		t.Fatalf("FindWith 失败: %v", err)
	}
	want := []any{10, 20, 30, 40, 50}
	for i, d := range docs {
		if !ageEq(d, want[i].(int)) {
			t.Errorf("位置 %d 期望 age=%v，实际 %v", i, want[i], d["age"])
		}
	}
}

// TestSortFreeDescending 验证降序排序通过索引反向遍历满足。
func TestSortFreeDescending(t *testing.T) {
	coll := seedAges(t, true)
	docs, err := coll.FindWith(FindOptions{Sort: []SortField{{Field: "age", Order: -1}}})
	if err != nil {
		t.Fatalf("FindWith 失败: %v", err)
	}
	want := []any{50, 40, 30, 20, 10}
	for i, d := range docs {
		if !ageEq(d, want[i].(int)) {
			t.Errorf("位置 %d 期望 age=%v，实际 %v", i, want[i], d["age"])
		}
	}
}

// TestSortFreeConsistentWithScan 验证有/无索引的排序结果完全一致。
func TestSortFreeConsistentWithScan(t *testing.T) {
	indexed := seedAges(t, true)
	plain := seedAges(t, false)

	opts := FindOptions{Sort: []SortField{{Field: "age", Order: 1}}}
	a, _ := indexed.FindWith(opts)
	b, _ := plain.FindWith(opts)
	if len(a) != len(b) {
		t.Fatalf("结果数不一致：indexed=%d plain=%d", len(a), len(b))
	}
	for i := range a {
		if a[i]["age"] != b[i]["age"] {
			t.Errorf("位置 %d 排序不一致：indexed=%v plain=%v", i, a[i]["age"], b[i]["age"])
		}
	}
}

// TestSortFreeWithSkipLimit 验证 sort 免排序与 skip/limit 组合分页正确。
func TestSortFreeWithSkipLimit(t *testing.T) {
	coll := seedAges(t, true)
	docs, err := coll.FindWith(FindOptions{
		Sort:  []SortField{{Field: "age", Order: 1}},
		Skip:  1,
		Limit: 2,
	})
	if err != nil {
		t.Fatalf("FindWith 失败: %v", err)
	}
	// 升序 [10,20,30,40,50]，skip 1 取 2 => [20,30]。
	if len(docs) != 2 || !ageEq(docs[0], 20) || !ageEq(docs[1], 30) {
		t.Errorf("期望 [20,30]，实际 %+v", docIDs(docs))
	}
}

// TestExplainSortInMemory 验证 ExplainWithSort 在命中索引时报告免排序。
func TestExplainSortInMemory(t *testing.T) {
	coll := seedAges(t, true)
	// 命中索引：免排序。
	plan, err := coll.ExplainWithSort(bson.M{}, []SortField{{Field: "age", Order: 1}})
	if err != nil {
		t.Fatalf("ExplainWithSort 失败: %v", err)
	}
	if plan.SortInMemory {
		t.Error("命中索引顺序时应免排序（SortInMemory=false）")
	}
	if plan.PlanKind != "SORT" {
		t.Errorf("期望 PlanKind=SORT，实际 %q", plan.PlanKind)
	}

	// 无索引字段排序：需内存排序。
	plan2, _ := coll.ExplainWithSort(bson.M{}, []SortField{{Field: "name", Order: 1}})
	if !plan2.SortInMemory {
		t.Error("无匹配索引时应需要内存排序（SortInMemory=true）")
	}
}
