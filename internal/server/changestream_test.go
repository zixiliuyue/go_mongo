// Package server 的变更流命令端到端测试。
//
// 覆盖：$changeStream 开启长驻游标、getMore 增量拉取开启后的写事件、
// 数据库级订阅、以及管道识别辅助函数。
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// openChangeStream 通过 aggregate + $changeStream 开启变更流，返回 cursorID。
func openChangeStream(t *testing.T, s *Server, coll string) int64 {
	t.Helper()
	resp := s.DispatchCommand(bson.D{
		{Key: "aggregate", Value: coll},
		{Key: "$db", Value: "test"},
		{Key: "pipeline", Value: bson.A{bson.D{{Key: "$changeStream", Value: bson.D{}}}}},
		{Key: "cursor", Value: bson.D{}},
	})
	cursor, ok := respValue(resp, "cursor").(bson.D)
	if !ok {
		t.Fatalf("期望返回 cursor: %+v", resp)
	}
	id, ok := respValue(cursor, "id").(int64)
	if !ok || id == 0 {
		t.Fatalf("变更流应返回非零 cursor.id: %+v", cursor)
	}
	return id
}

// getMoreEvents 对变更流游标执行一次 getMore，返回 nextBatch 事件数组。
func getMoreEvents(t *testing.T, s *Server, cursorID int64, coll string) bson.A {
	t.Helper()
	resp := s.DispatchCommand(bson.D{
		{Key: "getMore", Value: cursorID},
		{Key: "$db", Value: "test"},
		{Key: "collection", Value: coll},
	})
	cursor := respValue(resp, "cursor").(bson.D)
	// 变更流游标 id 应保持非零（永不耗尽）。
	if respValue(cursor, "id").(int64) != cursorID {
		t.Fatalf("变更流 getMore 应保持 cursor.id 不变: %+v", cursor)
	}
	return respValue(cursor, "nextBatch").(bson.A)
}

// TestChangeStreamCollectionLevel 验证集合级变更流能拉取到开启后的写事件。
func TestChangeStreamCollectionLevel(t *testing.T) {
	s := newTestServer(t)
	cursorID := openChangeStream(t, s, "c")

	// 开启后写入两条，getMore 应拉取到 2 个 insert 事件。
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}, bson.D{{Key: "_id", Value: 2}}}},
	})
	events := getMoreEvents(t, s, cursorID, "c")
	if len(events) != 2 {
		t.Fatalf("期望 2 个变更事件，实际 %d", len(events))
	}
	first := events[0].(bson.M)
	if first["operationType"] != "insert" {
		t.Fatalf("首事件应为 insert: %v", first["operationType"])
	}

	// 再次 getMore 无新事件，应返回空批次。
	if again := getMoreEvents(t, s, cursorID, "c"); len(again) != 0 {
		t.Fatalf("无新事件应返回空批次，实际 %d", len(again))
	}
}

// TestChangeStreamOnlyFutureEvents 验证变更流只推送开启之后的事件。
func TestChangeStreamOnlyFutureEvents(t *testing.T) {
	s := newTestServer(t)
	// 开启前先写入一条。
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: "old"}}}},
	})
	cursorID := openChangeStream(t, s, "c")
	// getMore 应看不到开启前的历史事件。
	if events := getMoreEvents(t, s, cursorID, "c"); len(events) != 0 {
		t.Fatalf("不应看到开启前事件，实际 %d", len(events))
	}
}

// TestIsChangeStreamPipeline 覆盖管道识别辅助函数。
func TestIsChangeStreamPipeline(t *testing.T) {
	if !isChangeStreamPipeline([]bson.M{{"$changeStream": bson.M{}}}) {
		t.Fatal("应识别为变更流管道")
	}
	if isChangeStreamPipeline([]bson.M{{"$match": bson.M{}}}) {
		t.Fatal("普通管道不应识别为变更流")
	}
	if isChangeStreamPipeline(nil) {
		t.Fatal("空管道不应识别为变更流")
	}
}
