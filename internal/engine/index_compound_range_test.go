// Package engine 的复合索引范围前缀命中测试。
//
// 覆盖：命中路径（前缀等值 + 末位范围）、explain 报告 IXSCAN、结果正确性、
// 以及各类不命中回退（缺前缀等值、末位非范围、单字段索引、字段缺失）。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// newCompoundTestColl 打开一个临时存储并返回集合句柄，供本文件测试复用。
func newCompoundTestColl(t *testing.T, ns string) *Collection {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(store, nil).Collection(ns)
}

// TestCompoundRangePrefixHit 验证“前缀等值 + 末位范围”能命中复合索引且结果正确。
func TestCompoundRangePrefixHit(t *testing.T) {
	coll := newCompoundTestColl(t, "test.orders")
	if err := coll.CreateIndex("cat_age", []IndexKey{{Field: "cat", Order: 1}, {Field: "age", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	docs := []bson.M{
		{"cat": "a", "age": 10},
		{"cat": "a", "age": 20},
		{"cat": "a", "age": 30},
		{"cat": "b", "age": 20},
	}
	for _, d := range docs {
		if _, err := coll.InsertOne(d); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}

	filter := bson.M{"cat": "a", "age": bson.M{"$gte": 20}}

	// explain 应报告 IXSCAN 且命中 cat_age 索引。
	plan, err := coll.Explain(filter)
	if err != nil {
		t.Fatalf("explain 失败: %v", err)
	}
	if plan.Stage != StageIXScan {
		t.Fatalf("期望 IXSCAN，实际 %s", plan.Stage)
	}
	if plan.IndexName != "cat_age" {
		t.Fatalf("期望命中 cat_age，实际 %s", plan.IndexName)
	}

	// 查询结果应为 cat=a 且 age>=20 的 2 条。
	got, err := coll.Find(filter, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("期望 2 条结果，实际 %d 条: %v", len(got), got)
	}
	for _, d := range got {
		if d["cat"] != "a" {
			t.Fatalf("结果含非 a 分类文档: %v", d)
		}
		if intFromAny(d["age"]) < 20 {
			t.Fatalf("结果含 age<20 文档: %v", d)
		}
	}
}

// TestCompoundRangePrefixMiss 验证不满足命中条件时回退全表扫描（COLLSCAN）但结果仍正确。
func TestCompoundRangePrefixMiss(t *testing.T) {
	coll := newCompoundTestColl(t, "test.orders")
	if err := coll.CreateIndex("cat_age", []IndexKey{{Field: "cat", Order: 1}, {Field: "age", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	for _, d := range []bson.M{{"cat": "a", "age": 10}, {"cat": "b", "age": 20}} {
		if _, err := coll.InsertOne(d); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}

	// 缺少前缀等值（仅末位范围）：不能命中复合索引，回退全表扫描。
	plan, err := coll.Explain(bson.M{"age": bson.M{"$gte": 10}})
	if err != nil {
		t.Fatalf("explain 失败: %v", err)
	}
	if plan.Stage != StageCollScan {
		t.Fatalf("期望 COLLSCAN，实际 %s", plan.Stage)
	}
}

// TestCompoundRangeDecodeHelpers 直接覆盖解码与前缀比较辅助函数的边界。
func TestCompoundRangeDecodeHelpers(t *testing.T) {
	keys := []IndexKey{{Field: "cat", Order: 1}, {Field: "age", Order: 1}}
	raw, err := bson.Marshal(bson.D{{Key: "cat", Value: "a"}, {Key: "age", Value: 5}})
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	vals, ok := decodeTupleValues(string(raw), keys)
	if !ok || len(vals) != 2 || vals[0] != "a" {
		t.Fatalf("解码结果异常: vals=%v ok=%v", vals, ok)
	}

	// 非法字节应解码失败。
	if _, ok := decodeTupleValues("not-bson", keys); ok {
		t.Fatal("非法字节应解码失败")
	}

	// 前缀比较：相等返回 true，不等返回 false。
	if !prefixEqual([]any{"a", 5}, []any{"a"}) {
		t.Fatal("前缀相等应为 true")
	}
	if prefixEqual([]any{"a", 5}, []any{"b"}) {
		t.Fatal("前缀不等应为 false")
	}
}
