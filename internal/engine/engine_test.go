package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/storage"
)

// newTestCollection 创建一个基于临时目录的引擎集合，供测试使用。
func newTestCollection(t *testing.T) *Collection {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	eng := New(store, nil)
	return eng.Collection("testdb.users")
}

// TestInsertAndFind 验证插入后可查询到文档。
func TestInsertAndFind(t *testing.T) {
	c := newTestCollection(t)
	id, err := c.InsertOne(bson.M{"name": "alice", "age": 30})
	if err != nil {
		t.Fatalf("插入失败: %v", err)
	}
	if _, ok := id.(primitive.ObjectID); !ok {
		t.Error("期望自动生成 ObjectID 作为 _id")
	}

	docs, err := c.Find(bson.M{"name": "alice"}, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(docs) != 1 || docs[0]["age"] != int32(30) {
		t.Errorf("查询结果不符: %+v", docs)
	}
}

// TestInsertDuplicateID 验证重复 _id 冲突。
func TestInsertDuplicateID(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "fixed", "v": 1})
	if _, err := c.InsertOne(bson.M{"_id": "fixed", "v": 2}); err == nil {
		t.Error("期望重复 _id 报错")
	}
}

// TestInsertDuplicateIDCode 验证重复 _id 返回 CodeDuplicateKey 错误码。
func TestInsertDuplicateIDCode(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "dup", "v": 1})
	_, err := c.InsertOne(bson.M{"_id": "dup", "v": 2})
	if err == nil {
		t.Fatal("期望重复 _id 报错")
	}
	if errs.CodeOf(err) != errs.CodeDuplicateKey {
		t.Errorf("期望错误码 CodeDuplicateKey, 实际 %d", errs.CodeOf(err))
	}
}

// TestInsertMany 验证批量插入。
func TestInsertMany(t *testing.T) {
	c := newTestCollection(t)
	ids, err := c.InsertMany([]bson.M{{"n": 1}, {"n": 2}, {"n": 3}})
	if err != nil {
		t.Fatalf("批量插入失败: %v", err)
	}
	if len(ids) != 3 {
		t.Errorf("期望插入 3 个, 实际 %d", len(ids))
	}
	count, _ := c.Count(bson.M{})
	if count != 3 {
		t.Errorf("期望集合有 3 个文档, 实际 %d", count)
	}
}

// TestFindOne 验证 FindOne 返回单个文档或 nil。
func TestFindOne(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"name": "bob"})
	doc, err := c.FindOne(bson.M{"name": "bob"})
	if err != nil || doc == nil {
		t.Fatalf("期望找到 bob: %v", err)
	}
	none, _ := c.FindOne(bson.M{"name": "none"})
	if none != nil {
		t.Error("期望未找到时返回 nil")
	}
}

// TestUpdateSet 验证 $set 更新。
func TestUpdateSet(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "u1", "name": "alice", "age": 30})
	n, err := c.UpdateOne(bson.M{"_id": "u1"}, bson.M{"$set": bson.M{"age": 31}})
	if err != nil || n != 1 {
		t.Fatalf("更新失败: n=%d err=%v", n, err)
	}
	doc, _ := c.FindOne(bson.M{"_id": "u1"})
	if doc["age"] != int32(31) {
		t.Errorf("期望 age=31, 实际 %v", doc["age"])
	}
}

// TestUpdateInc 验证 $inc 自增。
func TestUpdateInc(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "c1", "count": 5})
	c.UpdateOne(bson.M{"_id": "c1"}, bson.M{"$inc": bson.M{"count": 3}})
	doc, _ := c.FindOne(bson.M{"_id": "c1"})
	if doc["count"] != 8.0 {
		t.Errorf("期望 count=8, 实际 %v", doc["count"])
	}
	// 对不存在的字段 $inc 应初始化。
	c.UpdateOne(bson.M{"_id": "c1"}, bson.M{"$inc": bson.M{"new": 2}})
	doc, _ = c.FindOne(bson.M{"_id": "c1"})
	if doc["new"] != 2.0 {
		t.Errorf("期望 new=2, 实际 %v", doc["new"])
	}
}

// TestUpdateUnset 验证 $unset 删除字段。
func TestUpdateUnset(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "x", "a": 1, "b": 2})
	c.UpdateOne(bson.M{"_id": "x"}, bson.M{"$unset": bson.M{"b": ""}})
	doc, _ := c.FindOne(bson.M{"_id": "x"})
	if _, ok := doc["b"]; ok {
		t.Error("期望 b 字段被删除")
	}
}

// TestUpdateManyAndReplace 验证批量更新与整体替换。
func TestUpdateManyAndReplace(t *testing.T) {
	c := newTestCollection(t)
	c.InsertMany([]bson.M{{"g": "a", "v": 1}, {"g": "a", "v": 2}, {"g": "b", "v": 3}})
	n, _ := c.UpdateMany(bson.M{"g": "a"}, bson.M{"$set": bson.M{"tag": "x"}})
	if n != 2 {
		t.Errorf("期望更新 2 条, 实际 %d", n)
	}
	// 整体替换（无操作符），保留 _id。
	c.InsertOne(bson.M{"_id": "r1", "old": 1})
	c.UpdateOne(bson.M{"_id": "r1"}, bson.M{"fresh": 100})
	doc, _ := c.FindOne(bson.M{"_id": "r1"})
	if _, ok := doc["old"]; ok {
		t.Error("整体替换后旧字段应消失")
	}
	if doc["fresh"] != int32(100) || doc["_id"] != "r1" {
		t.Errorf("整体替换结果错误: %+v", doc)
	}
}

// TestDelete 验证删除操作。
func TestDelete(t *testing.T) {
	c := newTestCollection(t)
	c.InsertMany([]bson.M{{"g": "a"}, {"g": "a"}, {"g": "b"}})
	n, _ := c.DeleteOne(bson.M{"g": "a"})
	if n != 1 {
		t.Errorf("期望删除 1 条, 实际 %d", n)
	}
	n, _ = c.DeleteMany(bson.M{"g": "a"})
	if n != 1 {
		t.Errorf("期望删除剩余 1 条, 实际 %d", n)
	}
	count, _ := c.Count(bson.M{})
	if count != 1 {
		t.Errorf("期望剩余 1 条, 实际 %d", count)
	}
}

// TestCollectionIsolation 验证不同集合的数据相互隔离。
func TestCollectionIsolation(t *testing.T) {
	store, _ := storage.Open(storage.Options{Dir: t.TempDir()})
	defer store.Close()
	eng := New(store, nil)

	c1 := eng.Collection("db.coll1")
	c2 := eng.Collection("db.coll2")
	c1.InsertOne(bson.M{"x": 1})
	c2.InsertOne(bson.M{"x": 2})

	if n, _ := c1.Count(bson.M{}); n != 1 {
		t.Errorf("coll1 期望 1 条, 实际 %d", n)
	}
	if n, _ := c2.Count(bson.M{}); n != 1 {
		t.Errorf("coll2 期望 1 条, 实际 %d", n)
	}
}

// TestFindLimit 验证查询数量限制。
func TestFindLimit(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 10; i++ {
		c.InsertOne(bson.M{"n": i})
	}
	docs, _ := c.Find(bson.M{}, 3)
	if len(docs) != 3 {
		t.Errorf("期望限制返回 3 条, 实际 %d", len(docs))
	}
}

// TestInvalidFilter 验证非法过滤条件报错。
func TestInvalidFilter(t *testing.T) {
	c := newTestCollection(t)
	if _, err := c.Find(bson.M{"a": bson.M{"$unknown": 1}}, 0); err == nil {
		t.Error("期望非法过滤条件报错")
	}
}

// TestMetricsTracking 验证操作被指标收集器统计。
func TestMetricsTracking(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"a": 1})
	c.Find(bson.M{}, 0)
	snap := c.engine.Metrics().Snapshot()
	if snap.InsertCount != 1 || snap.FindCount != 1 {
		t.Errorf("指标统计错误: %+v", snap)
	}
}
