// Package server 的复合写命令（findAndModify / bulkWrite）处理器测试。
//
// 覆盖内容：
//   - findAndModify：update(new)/remove/upsert/未命中/错误参数
//   - bulkWrite：混合操作、ordered 遇错、unordered 汇总、错误参数
//   - 响应结构与错误码、codeName 一致性
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestFindAndModifyUpdateCommand 验证 findAndModify update 命令端到端。
func TestFindAndModifyUpdateCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}, {Key: "v", Value: 1}}}},
	})

	r := s.DispatchCommand(bson.D{
		{Key: "findAndModify", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{{Key: "_id", Value: 1}}},
		{Key: "update", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 42}}}}},
		{Key: "new", Value: true},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("findAndModify 应成功: %+v", r)
	}
	value, ok := respValue(r, "value").(bson.M)
	if !ok {
		t.Fatalf("value 应为文档: %+v", r)
	}
	if value["v"] != int32(42) && value["v"] != 42 {
		t.Errorf("new=true 应返回更新后 v=42: %+v", value)
	}
	le := respValue(r, "lastErrorObject").(bson.D)
	if respValue(le, "updatedExisting") != true {
		t.Errorf("updatedExisting 应为 true: %+v", le)
	}
}

// TestFindAndModifyRemoveCommand 验证 findAndModify remove 命令。
func TestFindAndModifyRemoveCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}}},
	})

	r := s.DispatchCommand(bson.D{
		{Key: "findAndModify", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{{Key: "_id", Value: 1}}},
		{Key: "remove", Value: true},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("remove 应成功: %+v", r)
	}
	if respValue(r, "value") == nil {
		t.Error("remove 应返回被删文档")
	}
}

// TestFindAndModifyUpsertCommand 验证 findAndModify upsert 命令。
func TestFindAndModifyUpsertCommand(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "findAndModify", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{{Key: "_id", Value: 9}}},
		{Key: "update", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 1}}}}},
		{Key: "upsert", Value: true},
		{Key: "new", Value: true},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("upsert 应成功: %+v", r)
	}
	le := respValue(r, "lastErrorObject").(bson.D)
	if respValue(le, "upserted") == nil {
		t.Errorf("应返回 upserted _id: %+v", le)
	}
}

// TestFindAndModifyNotFoundCommand 验证未命中且非 upsert 返回 value=null。
func TestFindAndModifyNotFoundCommand(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "findAndModify", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{{Key: "_id", Value: 404}}},
		{Key: "update", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 1}}}}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("未命中也应 ok=1: %+v", r)
	}
	if respValue(r, "value") != nil {
		t.Errorf("未命中 value 应为 nil: %+v", r)
	}
}

// TestFindAndModifyErrorsCommand 验证参数错误返回 ok=0。
func TestFindAndModifyErrorsCommand(t *testing.T) {
	s := newTestServer(t)
	// 缺少 update 且非 remove。
	r := s.DispatchCommand(bson.D{
		{Key: "findAndModify", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{{Key: "_id", Value: 1}}},
	})
	if respValue(r, "ok") != 0.0 {
		t.Errorf("缺少 update/remove 应报错: %+v", r)
	}
	// 缺集合名。
	r2 := s.DispatchCommand(bson.D{
		{Key: "findAndModify", Value: ""},
		{Key: "$db", Value: "test"},
	})
	if respValue(r2, "ok") != 0.0 {
		t.Errorf("缺集合名应报错: %+v", r2)
	}
}

// TestBulkWriteCommand 验证 bulkWrite 混合操作端到端。
func TestBulkWriteCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}, {Key: "v", Value: 1}}}},
	})

	r := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ops", Value: bson.A{
			bson.D{{Key: "insertOne", Value: bson.D{{Key: "document", Value: bson.D{{Key: "_id", Value: 2}}}}}},
			bson.D{{Key: "updateOne", Value: bson.D{
				{Key: "filter", Value: bson.D{{Key: "_id", Value: 1}}},
				{Key: "update", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 9}}}}},
			}}},
			bson.D{{Key: "deleteOne", Value: bson.D{{Key: "filter", Value: bson.D{{Key: "_id", Value: 2}}}}}},
		}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("bulkWrite 应成功: %+v", r)
	}
	if respValue(r, "insertedCount") != int32(1) {
		t.Errorf("insertedCount 应为 1: %+v", r)
	}
	if respValue(r, "modifiedCount") != int32(1) {
		t.Errorf("modifiedCount 应为 1: %+v", r)
	}
	if respValue(r, "deletedCount") != int32(1) {
		t.Errorf("deletedCount 应为 1: %+v", r)
	}
}

// TestBulkWriteUpsertCommand 验证 bulkWrite 的 upserted 响应。
func TestBulkWriteUpsertCommand(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ops", Value: bson.A{
			bson.D{{Key: "updateOne", Value: bson.D{
				{Key: "filter", Value: bson.D{{Key: "_id", Value: 5}}},
				{Key: "update", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 1}}}}},
				{Key: "upsert", Value: true},
			}}},
		}},
	})
	if respValue(r, "upsertedCount") != int32(1) {
		t.Errorf("upsertedCount 应为 1: %+v", r)
	}
	upserted, ok := respValue(r, "upserted").(bson.A)
	if !ok || len(upserted) != 1 {
		t.Errorf("upserted 应含 1 项: %+v", r)
	}
}

// TestBulkWriteOrderedErrorCommand 验证有序模式遇错返回 ok=0 且带计数。
func TestBulkWriteOrderedErrorCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}}},
	})
	r := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ordered", Value: true},
		{Key: "ops", Value: bson.A{
			bson.D{{Key: "insertOne", Value: bson.D{{Key: "document", Value: bson.D{{Key: "_id", Value: 2}}}}}},
			bson.D{{Key: "insertOne", Value: bson.D{{Key: "document", Value: bson.D{{Key: "_id", Value: 1}}}}}}, // 重复
		}},
	})
	if respValue(r, "ok") != 0.0 {
		t.Errorf("有序模式遇错应 ok=0: %+v", r)
	}
	if respValue(r, "insertedCount") != int32(1) {
		t.Errorf("应完成首条插入: %+v", r)
	}
}

// TestBulkWriteUnorderedErrorCommand 验证无序模式汇总 writeErrors 且 ok=1。
func TestBulkWriteUnorderedErrorCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}}},
	})
	r := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ordered", Value: false},
		{Key: "ops", Value: bson.A{
			bson.D{{Key: "insertOne", Value: bson.D{{Key: "document", Value: bson.D{{Key: "_id", Value: 1}}}}}}, // 重复
			bson.D{{Key: "insertOne", Value: bson.D{{Key: "document", Value: bson.D{{Key: "_id", Value: 2}}}}}},
		}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Errorf("无序模式应 ok=1: %+v", r)
	}
	we, ok := respValue(r, "writeErrors").(bson.A)
	if !ok || len(we) != 1 {
		t.Errorf("应汇总 1 条 writeError: %+v", r)
	}
	if respValue(r, "insertedCount") != int32(1) {
		t.Errorf("应完成第二条插入: %+v", r)
	}
}

// TestBulkWriteBadArgsCommand 验证非法参数返回错误。
func TestBulkWriteBadArgsCommand(t *testing.T) {
	s := newTestServer(t)
	// ops 非数组。
	r := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ops", Value: 1},
	})
	if respValue(r, "ok") != 0.0 {
		t.Errorf("ops 非数组应报错: %+v", r)
	}
	// 未知操作。
	r2 := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ops", Value: bson.A{bson.D{{Key: "frobnicate", Value: bson.D{}}}}},
	})
	if respValue(r2, "ok") != 0.0 {
		t.Errorf("未知操作应报错: %+v", r2)
	}
	// 多键操作文档。
	r3 := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ops", Value: bson.A{bson.D{
			{Key: "insertOne", Value: bson.D{}},
			{Key: "deleteOne", Value: bson.D{}},
		}}},
	})
	if respValue(r3, "ok") != 0.0 {
		t.Errorf("多键操作文档应报错: %+v", r3)
	}
}

// TestFindAndModifyParamErrorsCommand 覆盖 query/sort/fields 参数类型错误分支。
func TestFindAndModifyParamErrorsCommand(t *testing.T) {
	s := newTestServer(t)
	base := func(extra ...bson.E) bson.D {
		d := bson.D{
			{Key: "findAndModify", Value: "c"},
			{Key: "$db", Value: "test"},
			{Key: "update", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 1}}}}},
		}
		return append(d, extra...)
	}
	// query 非文档。
	if r := s.DispatchCommand(base(bson.E{Key: "query", Value: 1})); respValue(r, "ok") != 0.0 {
		t.Errorf("query 非文档应报错: %+v", r)
	}
	// sort 非文档。
	if r := s.DispatchCommand(base(bson.E{Key: "sort", Value: 1})); respValue(r, "ok") != 0.0 {
		t.Errorf("sort 非文档应报错: %+v", r)
	}
	// fields 非文档。
	if r := s.DispatchCommand(base(bson.E{Key: "fields", Value: 1})); respValue(r, "ok") != 0.0 {
		t.Errorf("fields 非文档应报错: %+v", r)
	}
	// update 缺失且非 remove。
	r := s.DispatchCommand(bson.D{
		{Key: "findAndModify", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{}},
		{Key: "update", Value: 1},
	})
	if respValue(r, "ok") != 0.0 {
		t.Errorf("update 非文档应报错: %+v", r)
	}
}

// TestBulkWriteReplaceOneCommand 验证 replaceOne 命令端到端。
func TestBulkWriteReplaceOneCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}, {Key: "a", Value: 1}}}},
	})
	r := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "ops", Value: bson.A{
			bson.D{{Key: "replaceOne", Value: bson.D{
				{Key: "filter", Value: bson.D{{Key: "_id", Value: 1}}},
				{Key: "replacement", Value: bson.D{{Key: "x", Value: 9}}},
			}}},
			bson.D{{Key: "updateMany", Value: bson.D{
				{Key: "filter", Value: bson.D{{Key: "x", Value: 9}}},
				{Key: "update", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "y", Value: 1}}}}},
			}}},
			bson.D{{Key: "deleteMany", Value: bson.D{{Key: "filter", Value: bson.D{{Key: "y", Value: 1}}}}}},
		}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("bulkWrite 应成功: %+v", r)
	}
	if respValue(r, "deletedCount") != int32(1) {
		t.Errorf("deleteMany 应删除 1 条: %+v", r)
	}
}

// TestParseBulkOpErrorsCommand 覆盖各操作缺字段/参数非文档的解析错误。
func TestParseBulkOpErrorsCommand(t *testing.T) {
	s := newTestServer(t)
	badOps := []bson.D{
		{{Key: "insertOne", Value: bson.D{}}},                                  // 缺 document
		{{Key: "updateOne", Value: bson.D{{Key: "filter", Value: bson.D{}}}}},  // 缺 update
		{{Key: "replaceOne", Value: bson.D{{Key: "filter", Value: bson.D{}}}}}, // 缺 replacement
		{{Key: "insertOne", Value: 1}},                                         // 参数非文档
	}
	for i, op := range badOps {
		r := s.DispatchCommand(bson.D{
			{Key: "bulkWrite", Value: "c"},
			{Key: "$db", Value: "test"},
			{Key: "ops", Value: bson.A{op}},
		})
		if respValue(r, "ok") != 0.0 {
			t.Errorf("用例 %d 期望报错: %+v", i, r)
		}
	}
}

// TestBulkWriteMissingCollection 验证缺集合名报错。
func TestBulkWriteMissingCollection(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "bulkWrite", Value: ""},
		{Key: "$db", Value: "test"},
		{Key: "ops", Value: bson.A{}},
	})
	if respValue(r, "ok") != 0.0 {
		t.Errorf("缺集合名应报错: %+v", r)
	}
}

// TestBoolFromCommand 覆盖 boolFromCommand 的各类型分支。
func TestBoolFromCommand(t *testing.T) {
	cases := []struct {
		val  any
		want bool
	}{
		{true, true},
		{false, false},
		{int(1), true},
		{int32(0), false},
		{int64(2), true},
		{float64(0), false},
		{"x", false},
	}
	for _, tc := range cases {
		if got := boolFromCommand(tc.val); got != tc.want {
			t.Errorf("boolFromCommand(%v)=%v, 期望 %v", tc.val, got, tc.want)
		}
	}
}
