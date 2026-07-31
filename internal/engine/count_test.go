// Package engine 的 Count 优化单元测试。
//
// 验证 count-only 扫描在各路径下的正确性与等价性：空过滤、_id 快路径、
// 索引命中、全表扫描回退、非法过滤错误，以及与 Find 结果的数量一致性。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestCountEmptyFilter 验证空过滤计数等于集合文档总数。
func TestCountEmptyFilter(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 30; i++ {
		c.InsertOne(bson.M{"_id": i, "v": i})
	}
	n, err := c.Count(bson.M{})
	if err != nil || n != 30 {
		t.Fatalf("空过滤计数应为 30: n=%d err=%v", n, err)
	}
}

// TestCountIDFastPath 验证 _id 等值计数走快路径（命中 1 / 未命中 0）。
func TestCountIDFastPath(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 10; i++ {
		c.InsertOne(bson.M{"_id": i})
	}
	if n, _ := c.Count(bson.M{"_id": 5}); n != 1 {
		t.Fatalf("命中 _id 计数应为 1，实际 %d", n)
	}
	if n, _ := c.Count(bson.M{"_id": 999}); n != 0 {
		t.Fatalf("未命中 _id 计数应为 0，实际 %d", n)
	}
}

// TestCountFilteredMatchesFind 验证带过滤计数与 Find 结果数量一致。
func TestCountFilteredMatchesFind(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 50; i++ {
		c.InsertOne(bson.M{"_id": i, "cat": i % 3, "v": i})
	}
	filter := bson.M{"cat": 1}
	docs, err := c.Find(filter, 0)
	if err != nil {
		t.Fatalf("Find 失败: %v", err)
	}
	n, err := c.Count(filter)
	if err != nil {
		t.Fatalf("Count 失败: %v", err)
	}
	if n != len(docs) {
		t.Fatalf("Count(%d) 应与 Find(%d) 一致", n, len(docs))
	}
}

// TestCountWithIndex 验证命中二级索引时的计数正确。
func TestCountWithIndex(t *testing.T) {
	c := newTestCollection(t)
	if err := c.CreateIndex("idx_cat", []IndexKey{{Field: "cat", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	for i := 0; i < 40; i++ {
		c.InsertOne(bson.M{"_id": i, "cat": i % 4})
	}
	n, err := c.Count(bson.M{"cat": 2})
	if err != nil || n != 10 {
		t.Fatalf("索引计数应为 10: n=%d err=%v", n, err)
	}
	// 复合条件：索引命中 cat=2，再复核 v 不存在（文档均无 v 字段，故全部满足）。
	n, err = c.Count(bson.M{"cat": 2, "v": bson.M{"$exists": false}})
	if err != nil {
		t.Fatalf("复合计数失败: %v", err)
	}
	if n != 10 {
		t.Fatalf("cat=2 且无 v 字段应为 10，实际 %d", n)
	}
	// 复合条件：索引命中 cat=2，再复核 v 存在（文档均无 v，故 0）。
	n, err = c.Count(bson.M{"cat": 2, "v": bson.M{"$exists": true}})
	if err != nil {
		t.Fatalf("复合计数失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("cat=2 且有 v 字段应为 0，实际 %d", n)
	}
}

// TestCountNestedPath 验证嵌套路径过滤计数正确（覆盖预切分路径）。
func TestCountNestedPath(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 20; i++ {
		c.InsertOne(bson.M{"_id": i, "u": bson.M{"age": i}})
	}
	n, err := c.Count(bson.M{"u.age": bson.M{"$gte": 10}})
	if err != nil || n != 10 {
		t.Fatalf("嵌套路径计数应为 10: n=%d err=%v", n, err)
	}
}

// TestCountInvalidFilter 验证非法过滤条件返回错误。
func TestCountInvalidFilter(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1})
	// $gt 的参数结构非法（$in 值必须是数组，此处给非数组触发编译错误）。
	_, err := c.Count(bson.M{"x": bson.M{"$in": 123}})
	if err == nil {
		t.Fatal("非法过滤应返回错误")
	}
}

// TestCountEmptyCollection 验证空集合计数为 0（边界）。
func TestCountEmptyCollection(t *testing.T) {
	c := newTestCollection(t)
	if n, err := c.Count(bson.M{}); err != nil || n != 0 {
		t.Fatalf("空集合计数应为 0: n=%d err=%v", n, err)
	}
	if n, err := c.Count(bson.M{"x": 1}); err != nil || n != 0 {
		t.Fatalf("空集合带过滤计数应为 0: n=%d err=%v", n, err)
	}
}
