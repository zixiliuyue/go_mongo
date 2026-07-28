// Package engine 的聚合增强阶段测试：$bucket / $facet / $graphLookup。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestAggBucket 验证 $bucket 按边界分桶并计数。
func TestAggBucket(t *testing.T) {
	coll := newTestCollection(t)
	for _, v := range []int{5, 15, 25, 35, 45} {
		coll.InsertOne(bson.M{"score": v})
	}
	// 边界 [0,10,20,40)：区间 [0,10) [10,20) [20,40)。45 落在区间外，无 default → 丢弃。
	out, err := coll.Aggregate([]bson.M{
		{"$bucket": bson.M{
			"groupBy":    "$score",
			"boundaries": []any{0, 10, 20, 40},
		}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	// 期望 3 个桶：[0,10)含5→1；[10,20)含15→1；[20,40)含25,35→2。
	if len(out) != 3 {
		t.Fatalf("期望 3 个桶，实际 %d：%+v", len(out), out)
	}
	wantCounts := map[int]int{0: 1, 10: 1, 20: 2}
	for _, b := range out {
		id := intFromAny(b["_id"])
		cnt := intFromAny(b["count"])
		if wantCounts[id] != cnt {
			t.Errorf("桶 _id=%d 期望 count=%d，实际 %d", id, wantCounts[id], cnt)
		}
	}
}

// TestAggBucketDefault 验证区间外文档归入 default 桶。
func TestAggBucketDefault(t *testing.T) {
	coll := newTestCollection(t)
	for _, v := range []int{5, 100, 200} {
		coll.InsertOne(bson.M{"score": v})
	}
	out, err := coll.Aggregate([]bson.M{
		{"$bucket": bson.M{
			"groupBy":    "$score",
			"boundaries": []any{0, 10},
			"default":    "other",
			"output":     bson.M{"count": bson.M{"$sum": 1}},
		}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	// [0,10) 含 5 → 1；other 含 100,200 → 2。
	var otherCount int
	for _, b := range out {
		if b["_id"] == "other" {
			otherCount = intFromAny(b["count"])
		}
	}
	if otherCount != 2 {
		t.Errorf("期望 default 桶 count=2，实际 %d：%+v", otherCount, out)
	}
}

// TestAggFacet 验证 $facet 并行子管道输出多个结果数组。
func TestAggFacet(t *testing.T) {
	coll := newTestCollection(t)
	for _, v := range []int{1, 2, 3, 4} {
		coll.InsertOne(bson.M{"v": v})
	}
	out, err := coll.Aggregate([]bson.M{
		{"$facet": bson.M{
			"total":   []any{bson.M{"$count": "n"}},
			"bigOnes": []any{bson.M{"$match": bson.M{"v": bson.M{"$gte": 3}}}},
		}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("$facet 应输出单条文档，实际 %d", len(out))
	}
	// total 子管道输出 [{n:4}]。
	total, _ := out[0]["total"].(bson.A)
	if len(total) != 1 {
		t.Errorf("total 应为单元素数组，实际 %+v", total)
	}
	// bigOnes 子管道输出 v>=3 的 2 条。
	big, _ := out[0]["bigOnes"].(bson.A)
	if len(big) != 2 {
		t.Errorf("bigOnes 期望 2 条，实际 %d", len(big))
	}
}

// TestAggGraphLookup 验证 $graphLookup 沿关系链递归查找。
func TestAggGraphLookup(t *testing.T) {
	// 构造上下级关系：a->b->c（reportsTo 指向上级 name）。
	coll := newTestCollection(t)
	emp := coll.engine.Collection(coll.namespace) // 同集合自关联
	_ = emp
	docs := []bson.M{
		{"name": "a", "reportsTo": "b"},
		{"name": "b", "reportsTo": "c"},
		{"name": "c"},
	}
	for _, d := range docs {
		coll.InsertOne(d)
	}

	// 从每个员工出发，沿 reportsTo -> name 递归，汇总所有上级链。
	out, err := coll.Aggregate([]bson.M{
		{"$match": bson.M{"name": "a"}},
		{"$graphLookup": bson.M{
			"from":             collName(coll.namespace),
			"startWith":        "$reportsTo",
			"connectFromField": "reportsTo",
			"connectToField":   "name",
			"as":               "chain",
		}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("期望 1 条结果，实际 %d", len(out))
	}
	chain, _ := out[0]["chain"].(bson.A)
	// a 的上级链应为 b 与 c 两条。
	if len(chain) != 2 {
		t.Errorf("期望上级链 2 条（b,c），实际 %d：%+v", len(chain), chain)
	}
}

// TestAggGraphLookupMaxDepth 验证 maxDepth 限制递归深度。
func TestAggGraphLookupMaxDepth(t *testing.T) {
	coll := newTestCollection(t)
	for _, d := range []bson.M{
		{"name": "a", "reportsTo": "b"},
		{"name": "b", "reportsTo": "c"},
		{"name": "c"},
	} {
		coll.InsertOne(d)
	}
	out, err := coll.Aggregate([]bson.M{
		{"$match": bson.M{"name": "a"}},
		{"$graphLookup": bson.M{
			"from":             collName(coll.namespace),
			"startWith":        "$reportsTo",
			"connectFromField": "reportsTo",
			"connectToField":   "name",
			"as":               "chain",
			"maxDepth":         0, // 仅直接命中（b），不再递归到 c
		}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	chain, _ := out[0]["chain"].(bson.A)
	if len(chain) != 1 {
		t.Errorf("maxDepth=0 应仅命中直接上级 b，实际 %d：%+v", len(chain), chain)
	}
}

// TestAggStageBadArgs 覆盖新阶段的非法参数。
func TestAggStageBadArgs(t *testing.T) {
	coll := newTestCollection(t)
	coll.InsertOne(bson.M{"v": 1})

	// $bucket 缺 boundaries。
	if _, err := coll.Aggregate([]bson.M{{"$bucket": bson.M{"groupBy": "$v"}}}); err == nil {
		t.Error("$bucket 缺 boundaries 应报错")
	}
	// $facet 空。
	if _, err := coll.Aggregate([]bson.M{{"$facet": bson.M{}}}); err == nil {
		t.Error("$facet 空应报错")
	}
	// $graphLookup 缺字段。
	if _, err := coll.Aggregate([]bson.M{{"$graphLookup": bson.M{"from": "x"}}}); err == nil {
		t.Error("$graphLookup 缺字段应报错")
	}
}

// collName 从命名空间 "db.coll" 提取集合名。
func collName(ns string) string {
	for i := 0; i < len(ns); i++ {
		if ns[i] == '.' {
			return ns[i+1:]
		}
	}
	return ns
}
