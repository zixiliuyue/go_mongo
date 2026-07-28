// Package engine 的索引选择器（index selector）单元测试。
//
// 覆盖：
//   - $in 多值命中（并集去重）；
//   - sortPlan：无过滤时按索引顺序输出；
//   - 等值/范围/$in 的选择优先级。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/query"
)

// TestSelectorInOperator 验证 $in 命中等值索引并返回各值桶的并集。
func TestSelectorInOperator(t *testing.T) {
	coll := newTestCollection(t)
	coll.InsertOne(bson.M{"_id": 1, "city": "bj"})
	coll.InsertOne(bson.M{"_id": 2, "city": "sh"})
	coll.InsertOne(bson.M{"_id": 3, "city": "gz"})
	coll.CreateIndex("city_1", []IndexKey{{Field: "city", Order: 1}})

	plan := coll.engine.indexes.selectPlan(coll.namespace, bson.M{"city": bson.M{"$in": []any{"bj", "sh"}}}, nil)
	if plan.kind != planIn {
		t.Fatalf("期望 planIn，实际 %v", plan.kind)
	}
	if len(plan.keys) != 2 {
		t.Errorf("期望 2 个候选主键，实际 %d", len(plan.keys))
	}
}

// TestSelectorSortPlan 验证无过滤时 sortPlan 按索引顺序输出全部主键。
func TestSelectorSortPlan(t *testing.T) {
	coll := newTestCollection(t)
	coll.InsertOne(bson.M{"_id": 3, "age": 30})
	coll.InsertOne(bson.M{"_id": 1, "age": 10})
	coll.InsertOne(bson.M{"_id": 2, "age": 20})
	coll.CreateIndex("age_1", []IndexKey{{Field: "age", Order: 1}})

	plan := coll.engine.indexes.selectPlan(coll.namespace, bson.M{}, []SortField{{Field: "age", Order: 1}})
	if plan.kind != planSort {
		t.Fatalf("期望 planSort，实际 %v", plan.kind)
	}
	if !plan.ordered {
		t.Error("期望 ordered=true（索引升序=排序升序）")
	}
	// 按 age 升序的 _id 应为 [1,2,3]。
	docs, _, err := coll.scanForFind(bson.M{}, newEmptyMatcher(), []SortField{{Field: "age", Order: 1}}, 0)
	if err != nil {
		t.Fatalf("scanForFind 失败: %v", err)
	}
	if len(docs) != 3 || query.CompareValues(docs[0]["_id"], 1) != 0 ||
		query.CompareValues(docs[1]["_id"], 2) != 0 || query.CompareValues(docs[2]["_id"], 3) != 0 {
		t.Errorf("期望按 age 升序的 _id=[1,2,3]，实际 %+v", docIDs(docs))
	}
}

// TestSelectorFallback 验证无可用索引时 planNone。
func TestSelectorFallback(t *testing.T) {
	coll := newTestCollection(t)
	coll.InsertOne(bson.M{"_id": 1, "a": 1})

	plan := coll.engine.indexes.selectPlan(coll.namespace, bson.M{"a": 1}, nil)
	if plan.kind != planNone {
		t.Errorf("无索引时应为 planNone，实际 %v", plan.kind)
	}
}

// docIDs 提取文档切片中的 _id 值列表（用于断言顺序）。
func docIDs(docs []bson.M) []any {
	ids := make([]any, len(docs))
	for i, d := range docs {
		ids[i] = d["_id"]
	}
	return ids
}

// newEmptyMatcher 创建一个匹配所有文档的空 matcher（过滤条件为 {}）。
func newEmptyMatcher() *query.Matcher {
	m, _ := query.Compile(map[string]any{})
	return m
}
