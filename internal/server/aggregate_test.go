// Package server 的 aggregate 命令处理器单元测试。
//
// 覆盖内容：
//   - aggregate 端到端：$match + $group 分组求和
//   - pipeline 非数组 / 阶段非文档的错误响应
//   - cursor.batchSize 生效时返回非零游标并可通过 getMore 续取
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestAggregateGroupCommand 验证 aggregate 命令端到端分组聚合。
func TestAggregateGroupCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "sales"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{
			bson.D{{Key: "cat", Value: "a"}, {Key: "qty", Value: 10}},
			bson.D{{Key: "cat", Value: "a"}, {Key: "qty", Value: 20}},
			bson.D{{Key: "cat", Value: "b"}, {Key: "qty", Value: 5}},
		}},
	})

	r := s.DispatchCommand(bson.D{
		{Key: "aggregate", Value: "sales"},
		{Key: "$db", Value: "test"},
		{Key: "pipeline", Value: bson.A{
			bson.D{{Key: "$match", Value: bson.D{{Key: "cat", Value: "a"}}}},
			bson.D{{Key: "$group", Value: bson.D{
				{Key: "_id", Value: "$cat"},
				{Key: "total", Value: bson.D{{Key: "$sum", Value: "$qty"}}},
			}}},
		}},
		{Key: "cursor", Value: bson.D{}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("聚合命令应成功: %+v", r)
	}
	cursor := respValue(r, "cursor").(bson.D)
	batch := respValue(cursor, "firstBatch").(bson.A)
	if len(batch) != 1 {
		t.Fatalf("期望 1 个分组: %+v", batch)
	}
	group := batch[0].(bson.M)
	if group["_id"] != "a" || group["total"].(float64) != 30 {
		t.Errorf("cat=a 求和应为 30: %+v", group)
	}
}

// TestAggregateBadPipeline 验证 pipeline 非数组时报错。
func TestAggregateBadPipeline(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "aggregate", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "pipeline", Value: 1},
	})
	if respValue(r, "ok") != 0.0 {
		t.Error("pipeline 非数组应报错")
	}
}

// TestAggregateBadStage 验证阶段非文档时报错。
func TestAggregateBadStage(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "aggregate", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "pipeline", Value: bson.A{1}},
	})
	if respValue(r, "ok") != 0.0 {
		t.Error("阶段非文档应报错")
	}
}

// TestAggregateCursorBatch 验证 aggregate 的 batchSize 分批与 getMore 续取。
func TestAggregateCursorBatch(t *testing.T) {
	s := newTestServer(t)
	insertN(t, s, "test", "c", 6)

	r := s.DispatchCommand(bson.D{
		{Key: "aggregate", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "pipeline", Value: bson.A{
			bson.D{{Key: "$sort", Value: bson.D{{Key: "i", Value: 1}}}},
		}},
		{Key: "cursor", Value: bson.D{{Key: "batchSize", Value: 4}}},
	})
	cursor := respValue(r, "cursor").(bson.D)
	id := respValue(cursor, "id").(int64)
	if id == 0 {
		t.Fatal("6 条结果 + batchSize 4，期望非零游标")
	}
	if len(respValue(cursor, "firstBatch").(bson.A)) != 4 {
		t.Errorf("首批应为 4 条: %+v", cursor)
	}

	r2 := s.DispatchCommand(bson.D{
		{Key: "getMore", Value: id},
		{Key: "collection", Value: "c"},
		{Key: "$db", Value: "test"},
	})
	c2 := respValue(r2, "cursor").(bson.D)
	if len(respValue(c2, "nextBatch").(bson.A)) != 2 {
		t.Errorf("第二批应为剩余 2 条: %+v", c2)
	}
}
