// Package engine 的 _id 主键直取快路径（IDHACK）单元测试。
//
// 覆盖：快路径识别（正常/边界/不适用回退）、直取正确性、与全表扫描的等价性、
// 更新/删除经由快路径的行为一致性。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestIDFastPathKeyDetection 覆盖快路径适用性判定的各种情况。
func TestIDFastPathKeyDetection(t *testing.T) {
	c := newTestCollection(t)

	// 适用：仅 _id 标量等值。
	if _, ok := c.idFastPathKey(bson.M{"_id": 1}); !ok {
		t.Error("{_id:1} 应可走快路径")
	}
	if _, ok := c.idFastPathKey(bson.M{"_id": "abc"}); !ok {
		t.Error("{_id:\"abc\"} 应可走快路径")
	}
	// 不适用：含额外字段。
	if _, ok := c.idFastPathKey(bson.M{"_id": 1, "x": 2}); ok {
		t.Error("含额外字段不应走快路径")
	}
	// 不适用：无 _id。
	if _, ok := c.idFastPathKey(bson.M{"name": "a"}); ok {
		t.Error("无 _id 不应走快路径")
	}
	// 不适用：_id 为操作符文档。
	if _, ok := c.idFastPathKey(bson.M{"_id": bson.M{"$in": bson.A{1, 2}}}); ok {
		t.Error("{_id:{$in:...}} 不应走快路径")
	}
	if _, ok := c.idFastPathKey(bson.M{"_id": bson.M{"$gt": 1}}); ok {
		t.Error("{_id:{$gt:1}} 不应走快路径")
	}
	// 空过滤不适用。
	if _, ok := c.idFastPathKey(bson.M{}); ok {
		t.Error("空过滤不应走快路径")
	}
}

// TestIDFastPathFindEquivalence 验证快路径查询结果与全表扫描一致。
func TestIDFastPathFindEquivalence(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 50; i++ {
		c.InsertOne(bson.M{"_id": i, "v": i * 10})
	}

	// 命中：应返回唯一文档。
	docs, err := c.Find(bson.M{"_id": 25}, 0)
	if err != nil || len(docs) != 1 {
		t.Fatalf("快路径查询异常: err=%v docs=%v", err, docs)
	}
	if v, _ := toNumber(docs[0]["v"]); v != 250 {
		t.Fatalf("查询值异常: %v", docs[0]["v"])
	}
	// 未命中：应返回空。
	docs, err = c.Find(bson.M{"_id": 9999}, 0)
	if err != nil || len(docs) != 0 {
		t.Fatalf("未命中应返回空: err=%v docs=%v", err, docs)
	}
}

// TestIDFastPathObjectID 验证 ObjectID 类型 _id 的快路径直取。
func TestIDFastPathObjectID(t *testing.T) {
	c := newTestCollection(t)
	oid := primitive.NewObjectID()
	c.InsertOne(bson.M{"_id": oid, "name": "x"})

	docs, err := c.Find(bson.M{"_id": oid}, 0)
	if err != nil || len(docs) != 1 || docs[0]["name"] != "x" {
		t.Fatalf("ObjectID 快路径查询异常: err=%v docs=%v", err, docs)
	}
}

// TestIDFastPathUpdateDelete 验证经快路径的 UpdateOne/DeleteOne 行为正确。
func TestIDFastPathUpdateDelete(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 20; i++ {
		c.InsertOne(bson.M{"_id": i, "v": i})
	}

	// 更新。
	n, err := c.UpdateOne(bson.M{"_id": 7}, bson.M{"$set": bson.M{"v": 700}})
	if err != nil || n != 1 {
		t.Fatalf("快路径更新异常: n=%d err=%v", n, err)
	}
	docs, _ := c.Find(bson.M{"_id": 7}, 0)
	if v, _ := toNumber(docs[0]["v"]); v != 700 {
		t.Fatalf("更新结果异常: %v", docs[0])
	}

	// 删除。
	n, err = c.DeleteOne(bson.M{"_id": 7})
	if err != nil || n != 1 {
		t.Fatalf("快路径删除异常: n=%d err=%v", n, err)
	}
	docs, _ = c.Find(bson.M{"_id": 7}, 0)
	if len(docs) != 0 {
		t.Fatalf("删除后应查不到: %v", docs)
	}
	// 删除不存在的 _id：返回 0。
	n, err = c.DeleteOne(bson.M{"_id": 7})
	if err != nil || n != 0 {
		t.Fatalf("删除不存在文档应返回 0: n=%d err=%v", n, err)
	}
}

// TestIDFastPathFindWithSort 验证 FindWith 经快路径返回单条且被视为有序。
func TestIDFastPathFindWithSort(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "v": 1})
	docs, err := c.FindWith(FindOptions{
		Filter: bson.M{"_id": 1},
		Sort:   []SortField{{Field: "v", Order: 1}},
	})
	if err != nil || len(docs) != 1 {
		t.Fatalf("FindWith 快路径异常: err=%v docs=%v", err, docs)
	}
}
