// Package engine 的字段投影（projection）与统一查询入口 FindWith 单元测试。
//
// 覆盖内容：
//   - 包含式投影 {field: 1}：仅返回列出字段（含默认 _id）
//   - 排除式投影 {field: 0}：返回除列出字段外的所有字段
//   - _id 显式排除 {_id: 0}
//   - 嵌套路径投影 {"a.b": 1}
//   - 包含/排除混用报错
//   - FindWith 的 skip/limit/sort/projection 组合语义
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestProjectionInclude 验证包含式投影仅保留列出字段与 _id。
func TestProjectionInclude(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "p1", "name": "alice", "age": 30, "city": "北京"})

	docs, err := c.FindWith(FindOptions{
		Filter:     bson.M{"_id": "p1"},
		Projection: bson.M{"name": 1},
	})
	if err != nil {
		t.Fatalf("投影查询失败: %v", err)
	}
	if len(docs) != 1 {
		t.Fatalf("期望 1 个文档, 实际 %d", len(docs))
	}
	d := docs[0]
	// 应保留 name 与 _id，其余字段被裁剪。
	if d["name"] != "alice" || d["_id"] != "p1" {
		t.Errorf("包含式投影应保留 name 与 _id: %+v", d)
	}
	if _, ok := d["age"]; ok {
		t.Errorf("包含式投影不应返回 age: %+v", d)
	}
	if _, ok := d["city"]; ok {
		t.Errorf("包含式投影不应返回 city: %+v", d)
	}
}

// TestProjectionExclude 验证排除式投影返回除列出字段外的所有字段。
func TestProjectionExclude(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "p2", "name": "bob", "age": 25, "city": "上海"})

	docs, err := c.FindWith(FindOptions{
		Filter:     bson.M{"_id": "p2"},
		Projection: bson.M{"age": 0},
	})
	if err != nil {
		t.Fatalf("投影查询失败: %v", err)
	}
	d := docs[0]
	if _, ok := d["age"]; ok {
		t.Errorf("排除式投影应剔除 age: %+v", d)
	}
	if d["name"] != "bob" || d["city"] != "上海" || d["_id"] != "p2" {
		t.Errorf("排除式投影应保留其余字段: %+v", d)
	}
}

// TestProjectionExcludeID 验证 {_id: 0} 可显式排除 _id。
func TestProjectionExcludeID(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "p3", "name": "carol", "age": 40})

	docs, err := c.FindWith(FindOptions{
		Filter:     bson.M{"_id": "p3"},
		Projection: bson.M{"name": 1, "_id": 0},
	})
	if err != nil {
		t.Fatalf("投影查询失败: %v", err)
	}
	d := docs[0]
	if _, ok := d["_id"]; ok {
		t.Errorf("{_id:0} 应排除 _id: %+v", d)
	}
	if d["name"] != "carol" {
		t.Errorf("应保留 name: %+v", d)
	}
}

// TestProjectionNested 验证嵌套路径投影 {"profile.city": 1}。
func TestProjectionNested(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{
		"_id":     "p4",
		"name":    "dave",
		"profile": bson.M{"city": "广州", "zip": "510000"},
	})

	docs, err := c.FindWith(FindOptions{
		Filter:     bson.M{"_id": "p4"},
		Projection: bson.M{"profile.city": 1, "_id": 0},
	})
	if err != nil {
		t.Fatalf("嵌套投影失败: %v", err)
	}
	d := docs[0]
	prof, ok := d["profile"].(bson.M)
	if !ok {
		t.Fatalf("profile 应为子文档: %+v", d)
	}
	if prof["city"] != "广州" {
		t.Errorf("应保留 profile.city: %+v", prof)
	}
	if _, ok := prof["zip"]; ok {
		t.Errorf("不应保留 profile.zip: %+v", prof)
	}
	if _, ok := d["name"]; ok {
		t.Errorf("不应保留 name: %+v", d)
	}
}

// TestProjectionMixedError 验证包含与排除混用（除 _id 外）应报错。
func TestProjectionMixedError(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "p5", "a": 1, "b": 2})

	_, err := c.FindWith(FindOptions{
		Projection: bson.M{"a": 1, "b": 0},
	})
	if err == nil {
		t.Error("包含与排除混用应报错")
	}
}

// TestFindWithSkipLimit 验证 skip 与 limit 组合在排序后的分页语义。
func TestFindWithSkipLimit(t *testing.T) {
	c := newTestCollection(t)
	for i := 1; i <= 5; i++ {
		c.InsertOne(bson.M{"_id": i, "n": i})
	}

	// 按 n 升序，跳过前 2 条，取 2 条 => n=3,4。
	docs, err := c.FindWith(FindOptions{
		Sort:  []SortField{{Field: "n", Order: 1}},
		Skip:  2,
		Limit: 2,
	})
	if err != nil {
		t.Fatalf("分页查询失败: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("期望 2 个文档, 实际 %d", len(docs))
	}
	if docs[0]["n"] != int32(3) || docs[1]["n"] != int32(4) {
		t.Errorf("分页结果应为 n=3,4: %+v", docs)
	}
}

// TestFindWithSkipBeyond 验证 skip 超过结果集大小时返回空。
func TestFindWithSkipBeyond(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "n": 1})

	docs, err := c.FindWith(FindOptions{Skip: 10})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(docs) != 0 {
		t.Errorf("skip 超界应返回空, 实际 %d", len(docs))
	}
}

// TestFindWithBadSort 验证非法排序方向报错。
func TestFindWithBadSort(t *testing.T) {
	c := newTestCollection(t)
	_, err := c.FindWith(FindOptions{Sort: []SortField{{Field: "n", Order: 2}}})
	if err == nil {
		t.Error("非法排序方向应报错")
	}
}

// TestFindWithProjectionNotMutateSource 验证投影不修改底层存储的原始文档。
func TestFindWithProjectionNotMutateSource(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "p6", "a": 1, "b": 2})

	// 先做一次排除式投影。
	if _, err := c.FindWith(FindOptions{Projection: bson.M{"b": 0}}); err != nil {
		t.Fatalf("投影失败: %v", err)
	}
	// 再做完整查询，应仍能查到 b 字段。
	docs, err := c.Find(bson.M{"_id": "p6"}, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if docs[0]["b"] != int32(2) {
		t.Errorf("投影不应影响原始文档: %+v", docs[0])
	}
}
