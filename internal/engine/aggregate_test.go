// Package engine 的聚合管道（aggregation pipeline）单元测试。
//
// 覆盖内容：
//   - $match / $project / $sort / $skip / $limit / $count 各阶段
//   - $group 分组与 $sum/$avg/$min/$max/$first/$last/$push 累加器
//   - 多阶段组合管道
//   - 非法阶段与非法参数的错误处理
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// seedAggDocs 插入一组销售数据，供聚合测试复用。
func seedAggDocs(t *testing.T) *Collection {
	t.Helper()
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "cat": "a", "qty": 10, "price": 2.0})
	c.InsertOne(bson.M{"_id": 2, "cat": "a", "qty": 20, "price": 3.0})
	c.InsertOne(bson.M{"_id": 3, "cat": "b", "qty": 5, "price": 4.0})
	c.InsertOne(bson.M{"_id": 4, "cat": "b", "qty": 15, "price": 1.0})
	return c
}

// TestAggregateMatchSortLimit 验证 $match + $sort + $limit 组合。
func TestAggregateMatchSortLimit(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$match": bson.M{"cat": "a"}},
		{"$sort": bson.D{{Key: "qty", Value: -1}}},
		{"$limit": 1},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(docs) != 1 || docs[0]["_id"] != int32(2) {
		t.Errorf("期望 cat=a 中 qty 最大的 _id=2: %+v", docs)
	}
}

// TestAggregateSkip 验证 $skip 阶段。
func TestAggregateSkip(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
		{"$skip": 3},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(docs) != 1 || docs[0]["_id"] != int32(4) {
		t.Errorf("$skip 3 应剩 _id=4: %+v", docs)
	}
}

// TestAggregateProject 验证 $project 阶段裁剪字段。
func TestAggregateProject(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$match": bson.M{"_id": 1}},
		{"$project": bson.M{"cat": 1, "_id": 0}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	d := docs[0]
	if d["cat"] != "a" {
		t.Errorf("应保留 cat: %+v", d)
	}
	if _, ok := d["_id"]; ok {
		t.Errorf("应排除 _id: %+v", d)
	}
	if _, ok := d["qty"]; ok {
		t.Errorf("不应保留 qty: %+v", d)
	}
}

// TestAggregateCount 验证 $count 阶段。
func TestAggregateCount(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$match": bson.M{"cat": "b"}},
		{"$count": "total"},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(docs) != 1 || docs[0]["total"] != int32(2) {
		t.Errorf("$count 应为 2: %+v", docs)
	}
}

// TestAggregateGroupSum 验证 $group + $sum 分组求和与计数。
func TestAggregateGroupSum(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$group": bson.M{
			"_id":    "$cat",
			"totQty": bson.M{"$sum": "$qty"},
			"cnt":    bson.M{"$sum": 1},
		}},
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("期望 2 个分组: %+v", docs)
	}
	// cat=a: qty 10+20=30, cnt=2
	if docs[0]["_id"] != "a" || docs[0]["totQty"].(float64) != 30 || docs[0]["cnt"].(float64) != 2 {
		t.Errorf("cat=a 分组结果错误: %+v", docs[0])
	}
	// cat=b: qty 5+15=20, cnt=2
	if docs[1]["_id"] != "b" || docs[1]["totQty"].(float64) != 20 {
		t.Errorf("cat=b 分组结果错误: %+v", docs[1])
	}
}

// TestAggregateGroupAvgMinMax 验证 $avg / $min / $max 累加器。
func TestAggregateGroupAvgMinMax(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$group": bson.M{
			"_id":    "$cat",
			"avgQty": bson.M{"$avg": "$qty"},
			"minPr":  bson.M{"$min": "$price"},
			"maxPr":  bson.M{"$max": "$price"},
		}},
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	// cat=a: avg qty=(10+20)/2=15, min price=2, max price=3
	a := docs[0]
	if a["avgQty"].(float64) != 15 {
		t.Errorf("cat=a avgQty 应为 15: %+v", a)
	}
	if a["minPr"].(float64) != 2.0 || a["maxPr"].(float64) != 3.0 {
		t.Errorf("cat=a min/max price 错误: %+v", a)
	}
}

// TestAggregateGroupPushFirstLast 验证 $push / $first / $last 累加器。
func TestAggregateGroupPushFirstLast(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
		{"$group": bson.M{
			"_id":    "$cat",
			"ids":    bson.M{"$push": "$_id"},
			"firstQ": bson.M{"$first": "$qty"},
			"lastQ":  bson.M{"$last": "$qty"},
		}},
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	a := docs[0]
	ids, ok := a["ids"].([]any)
	if !ok || len(ids) != 2 {
		t.Fatalf("cat=a 的 ids 应含 2 个元素: %+v", a)
	}
	if a["firstQ"].(int32) != 10 || a["lastQ"].(int32) != 20 {
		t.Errorf("cat=a first/last qty 错误: %+v", a)
	}
}

// TestAggregateGroupNullID 验证 _id:null 时全部归为一组。
func TestAggregateGroupNullID(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate([]bson.M{
		{"$group": bson.M{"_id": nil, "total": bson.M{"$sum": "$qty"}}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(docs) != 1 || docs[0]["total"].(float64) != 50 {
		t.Errorf("全局分组求和应为 50: %+v", docs)
	}
}

// TestAggregateEmptyPipeline 验证空管道返回全部文档。
func TestAggregateEmptyPipeline(t *testing.T) {
	c := seedAggDocs(t)
	docs, err := c.Aggregate(nil)
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(docs) != 4 {
		t.Errorf("空管道应返回全部 4 个文档: %d", len(docs))
	}
}

// TestAggregateErrors 验证各类非法输入的错误处理。
func TestAggregateErrors(t *testing.T) {
	c := seedAggDocs(t)
	cases := []struct {
		name     string
		pipeline []bson.M
	}{
		{"未知阶段", []bson.M{{"$unknown": 1}}},
		{"多键阶段", []bson.M{{"$match": bson.M{}, "$limit": 1}}},
		{"$match 非文档", []bson.M{{"$match": 1}}},
		{"$limit 非正", []bson.M{{"$limit": 0}}},
		{"$skip 负数", []bson.M{{"$skip": -1}}},
		{"$count 空名", []bson.M{{"$count": ""}}},
		{"$sort 非法方向", []bson.M{{"$sort": bson.M{"a": 2}}}},
		{"$group 缺少 _id", []bson.M{{"$group": bson.M{"x": bson.M{"$sum": 1}}}}},
		{"$group 累加器非法", []bson.M{{"$group": bson.M{"_id": nil, "x": bson.M{"$bad": 1}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.Aggregate(tc.pipeline); err == nil {
				t.Errorf("期望 %s 报错", tc.name)
			}
		})
	}
}
