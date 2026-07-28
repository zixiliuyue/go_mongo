package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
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

// TestInsertResultWithError 验证 insertResultWithError 的响应文档格式。
func TestInsertResultWithError(t *testing.T) {
	err := errs.New(errs.CodeDuplicateKey, "重复的 _id")
	resp := insertResultWithError(5, err)

	if respValue(resp, "n") != int32(5) {
		t.Errorf("期望 n=5, 实际 %v", respValue(resp, "n"))
	}
	if respValue(resp, "ok") != 1.0 {
		t.Errorf("期望 ok=1, 实际 %v", respValue(resp, "ok"))
	}
	writeErrors, ok := respValue(resp, "writeErrors").(bson.A)
	if !ok || len(writeErrors) != 1 {
		t.Fatalf("期望 writeErrors 为长度为 1 的数组: %+v", resp)
	}
	firstErr, ok := writeErrors[0].(bson.D)
	if !ok {
		t.Fatalf("期望 writeErrors[0] 为 bson.D")
	}
	if respValue(firstErr, "index") != int32(5) {
		t.Errorf("期望 index=5, 实际 %v", respValue(firstErr, "index"))
	}
	if respValue(firstErr, "code") != int32(errs.CodeDuplicateKey) {
		t.Errorf("期望 code=%d, 实际 %v", errs.CodeDuplicateKey, respValue(firstErr, "code"))
	}
	if respValue(firstErr, "errmsg") != err.Error() {
		t.Errorf("期望 errmsg=%q, 实际 %v", err.Error(), respValue(firstErr, "errmsg"))
	}
}

// TestIntFromCommand 覆盖 intFromCommand 的所有类型分支。
func TestIntFromCommand(t *testing.T) {
	tests := []struct {
		name string
		val  any
		want int
	}{
		{"int32", int32(42), 42},
		{"int64", int64(99), 99},
		{"float64", float64(3.14), 3},
		{"int", 100, 100},
		{"nil", nil, 0},      // default 分支
		{"string", "abc", 0}, // default 分支
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := intFromCommand(tc.val)
			if got != tc.want {
				t.Errorf("intFromCommand(%v) = %d, 期望 %d", tc.val, got, tc.want)
			}
		})
	}
}

// TestToBSONM 覆盖 toBSONM 的 nil 分支。
func TestToBSONM(t *testing.T) {
	// nil 应返回空 bson.M 且 ok=true。
	m, ok := toBSONM(nil)
	if !ok {
		t.Error("期望 nil 返回 ok=true")
	}
	if m == nil {
		t.Error("期望 nil 返回非 nil 的 bson.M")
	}
	if len(m) != 0 {
		t.Errorf("期望空 bson.M, 实际 %v", m)
	}

	// 其他类型应返回 false。
	if _, ok := toBSONM(123); ok {
		t.Error("期望非文档类型返回 false")
	}
}

// TestToArray 覆盖 toArray 的 bson.A 分支。
func TestToArray(t *testing.T) {
	// bson.A 类型。
	a := bson.A{"a", "b"}
	arr, ok := toArray(a)
	if !ok {
		t.Error("期望 bson.A 返回 ok=true")
	}
	if len(arr) != 2 || arr[0] != "a" || arr[1] != "b" {
		t.Errorf("期望 [a b], 实际 %v", arr)
	}

	// 其他类型应返回 false。
	if _, ok := toArray(123); ok {
		t.Error("期望非数组类型返回 false")
	}
}
