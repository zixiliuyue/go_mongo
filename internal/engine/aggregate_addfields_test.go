// Package engine 的 $addFields 聚合阶段测试。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestAggAddFields 验证 $addFields 计算新字段并保留原字段。
func TestAggAddFields(t *testing.T) {
	coll := newTestCollection(t)
	coll.InsertOne(bson.M{"_id": 1, "price": 10.0, "qty": 3})

	out, err := coll.Aggregate([]bson.M{
		{"$addFields": bson.M{"total": bson.M{"$multiply": []any{"$price", "$qty"}}}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("期望 1 条结果，实际 %d", len(out))
	}
	// 新字段 total = 30，原字段 price/qty 保留。
	if out[0]["total"] != 30.0 {
		t.Errorf("期望 total=30，实际 %v", out[0]["total"])
	}
	if _, ok := out[0]["price"]; !ok {
		t.Errorf("原字段 price 应保留，实际 %+v", out[0])
	}
	if _, ok := out[0]["qty"]; !ok {
		t.Errorf("原字段 qty 应保留，实际 %+v", out[0])
	}
}

// TestAggSetAlias 验证 $set 作为 $addFields 的别名同样生效。
func TestAggSetAlias(t *testing.T) {
	coll := newTestCollection(t)
	coll.InsertOne(bson.M{"_id": 1, "name": "abc"})
	out, err := coll.Aggregate([]bson.M{
		{"$set": bson.M{"upper": bson.M{"$toUpper": "$name"}}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if out[0]["upper"] != "ABC" {
		t.Errorf("期望 upper=ABC，实际 %v", out[0]["upper"])
	}
}

// TestAggAddFieldsBadSpec 验证空/非法规格报错。
func TestAggAddFieldsBadSpec(t *testing.T) {
	coll := newTestCollection(t)
	coll.InsertOne(bson.M{"_id": 1})
	if _, err := coll.Aggregate([]bson.M{{"$addFields": bson.M{}}}); err == nil {
		t.Error("空 $addFields 规格应报错")
	}
}
