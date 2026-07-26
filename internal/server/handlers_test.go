package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestHandlerBadArguments 覆盖各命令处理器对非法参数的错误响应。
func TestHandlerBadArguments(t *testing.T) {
	s := newTestServer(t)

	// insert 缺少集合名。
	if r := s.DispatchCommand(bson.D{{Key: "insert", Value: ""}, {Key: "$db", Value: "t"}}); respValue(r, "ok") != 0.0 {
		t.Error("期望空集合名报错")
	}
	// insert documents 非数组。
	if r := s.DispatchCommand(bson.D{{Key: "insert", Value: "c"}, {Key: "$db", Value: "t"}, {Key: "documents", Value: "x"}}); respValue(r, "ok") != 0.0 {
		t.Error("期望 documents 非数组报错")
	}
	// update updates 非数组。
	if r := s.DispatchCommand(bson.D{{Key: "update", Value: "c"}, {Key: "$db", Value: "t"}, {Key: "updates", Value: 1}}); respValue(r, "ok") != 0.0 {
		t.Error("期望 updates 非数组报错")
	}
	// delete deletes 非数组。
	if r := s.DispatchCommand(bson.D{{Key: "delete", Value: "c"}, {Key: "$db", Value: "t"}, {Key: "deletes", Value: 1}}); respValue(r, "ok") != 0.0 {
		t.Error("期望 deletes 非数组报错")
	}
	// find filter 非文档。
	if r := s.DispatchCommand(bson.D{{Key: "find", Value: "c"}, {Key: "$db", Value: "t"}, {Key: "filter", Value: 1}}); respValue(r, "ok") != 0.0 {
		t.Error("期望 filter 非文档报错")
	}
}

// TestUpdateMulti 覆盖 multi=true 的批量更新路径。
func TestUpdateMulti(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{
			bson.D{{Key: "g", Value: "a"}},
			bson.D{{Key: "g", Value: "a"}},
		}},
	})
	r := s.DispatchCommand(bson.D{
		{Key: "update", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "updates", Value: bson.A{bson.D{
			{Key: "q", Value: bson.D{{Key: "g", Value: "a"}}},
			{Key: "u", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "x", Value: 1}}}}},
			{Key: "multi", Value: true},
		}}},
	})
	if respValue(r, "n") != int32(2) {
		t.Errorf("期望批量更新 2 条: %+v", r)
	}
}

// TestDeleteMany 覆盖 limit=0 的批量删除路径。
func TestDeleteManyCommand(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{
			bson.D{{Key: "g", Value: "a"}},
			bson.D{{Key: "g", Value: "a"}},
		}},
	})
	r := s.DispatchCommand(bson.D{
		{Key: "delete", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "deletes", Value: bson.A{bson.D{
			{Key: "q", Value: bson.D{{Key: "g", Value: "a"}}},
			{Key: "limit", Value: 0},
		}}},
	})
	if respValue(r, "n") != int32(2) {
		t.Errorf("期望批量删除 2 条: %+v", r)
	}
}

// TestFindInvalidFilterCompile 覆盖 find 过滤条件编译失败的错误响应。
func TestFindInvalidFilterCompile(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "find", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "filter", Value: bson.D{{Key: "a", Value: bson.D{{Key: "$bad", Value: 1}}}}},
	})
	if respValue(r, "ok") != 0.0 {
		t.Errorf("期望非法过滤条件返回 ok=0: %+v", r)
	}
}
