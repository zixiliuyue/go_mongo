// Package engine 的变更流与 oplog 测试。
//
// 覆盖：写操作产生 oplog 事件、按 opTime 增量拉取、命名空间过滤、
// 变更事件文档结构、oplog 环形容量裁剪，以及 oplog 未启用时的空返回。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// newCSTestEngine 打开临时存储并返回启用 oplog 的引擎。
func newCSTestEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(store, nil)
}

// TestOplogRecordsWrites 验证 insert/update/delete 都会产生 oplog 事件。
func TestOplogRecordsWrites(t *testing.T) {
	eng := newCSTestEngine(t)
	coll := eng.Collection("test.c")
	if _, err := coll.InsertOne(bson.M{"_id": 1, "v": 1}); err != nil {
		t.Fatalf("插入失败: %v", err)
	}
	if _, err := coll.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": 2}}); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if _, err := coll.DeleteOne(bson.M{"_id": 1}); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	events := eng.OplogSince(0)
	if len(events) != 3 {
		t.Fatalf("期望 3 条 oplog 事件，实际 %d", len(events))
	}
	if events[0].Op != opInsert || events[1].Op != opUpdate || events[2].Op != opDelete {
		t.Fatalf("事件类型顺序异常: %+v", events)
	}
	// opTime 单调递增。
	if !(events[0].OpTime < events[1].OpTime && events[1].OpTime < events[2].OpTime) {
		t.Fatal("opTime 应单调递增")
	}
}

// TestWatchChangesIncremental 验证按 resumeToken 增量拉取。
func TestWatchChangesIncremental(t *testing.T) {
	eng := newCSTestEngine(t)
	coll := eng.Collection("test.c")
	coll.InsertOne(bson.M{"_id": 1})
	after := eng.OplogLastOpTime()
	coll.InsertOne(bson.M{"_id": 2})

	// 从 after 之后仅应看到第二次插入。
	events := eng.WatchChanges("test.c", after)
	if len(events) != 1 {
		t.Fatalf("增量应只返回 1 条，实际 %d", len(events))
	}
	if events[0].OperationType != opInsert {
		t.Fatalf("类型应为 insert: %v", events[0].OperationType)
	}
	if events[0].FullDocument["_id"] != 2 {
		t.Fatalf("应为 _id=2 的文档: %v", events[0].FullDocument)
	}
}

// TestWatchChangesNSFilter 验证命名空间过滤（集合级 / 库级 / 全实例）。
func TestWatchChangesNSFilter(t *testing.T) {
	eng := newCSTestEngine(t)
	eng.Collection("db1.a").InsertOne(bson.M{"_id": 1})
	eng.Collection("db1.b").InsertOne(bson.M{"_id": 2})
	eng.Collection("db2.a").InsertOne(bson.M{"_id": 3})

	if got := eng.WatchChanges("db1.a", 0); len(got) != 1 {
		t.Fatalf("集合级过滤应 1 条，实际 %d", len(got))
	}
	if got := eng.WatchChanges("db1.", 0); len(got) != 2 {
		t.Fatalf("库级过滤应 2 条，实际 %d", len(got))
	}
	if got := eng.WatchChanges("", 0); len(got) != 3 {
		t.Fatalf("全实例应 3 条，实际 %d", len(got))
	}
}

// TestChangeEventToDocument 验证变更事件文档结构符合 MongoDB 约定。
func TestChangeEventToDocument(t *testing.T) {
	eng := newCSTestEngine(t)
	eng.Collection("test.users").InsertOne(bson.M{"_id": "u1", "name": "alice"})
	events := eng.WatchChanges("test.users", 0)
	doc := events[0].ToDocument()
	if doc["operationType"] != "insert" {
		t.Fatalf("operationType 应为 insert: %v", doc["operationType"])
	}
	nsm := doc["ns"].(bson.M)
	if nsm["db"] != "test" || nsm["coll"] != "users" {
		t.Fatalf("ns 解析异常: %v", nsm)
	}
	if doc["fullDocument"] == nil {
		t.Fatal("insert 事件应含 fullDocument")
	}
	if _, ok := doc["_id"].(bson.M)["_data"]; !ok {
		t.Fatal("应含 resumeToken _id._data")
	}
}

// TestOplogRingCapacity 验证 oplog 环形缓冲超过容量时丢弃最旧事件。
func TestOplogRingCapacity(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eng := New(store, nil)
	// 重置为小容量 oplog。
	eng.oplog = newOplog(3)

	coll := eng.Collection("test.c")
	for i := 0; i < 5; i++ {
		coll.InsertOne(bson.M{"_id": i})
	}
	events := eng.OplogSince(0)
	if len(events) != 3 {
		t.Fatalf("容量 3 应保留最近 3 条，实际 %d", len(events))
	}
	// 保留的应是最后 3 条（_id 2,3,4）。
	if events[0].Doc["_id"] != 2 {
		t.Fatalf("最旧保留应为 _id=2，实际 %v", events[0].Doc["_id"])
	}
}

// TestOplogDisabled 验证 oplog 未启用时相关 API 返回空。
func TestOplogDisabled(t *testing.T) {
	eng := newCSTestEngine(t)
	eng.oplog = nil // 手动关闭
	if eng.OplogSince(0) != nil {
		t.Fatal("未启用 oplog 应返回 nil")
	}
	if eng.OplogLastOpTime() != 0 {
		t.Fatal("未启用 oplog lastOpTime 应为 0")
	}
	if eng.WatchChanges("", 0) != nil {
		t.Fatal("未启用 oplog WatchChanges 应返回 nil")
	}
}
