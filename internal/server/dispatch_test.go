package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
)

// newTestServer 创建一个基于临时目录的服务器实例（不监听网络）。
func newTestServer(t *testing.T) *Server {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	eng := engine.New(store, nil)
	return New(Options{Engine: eng, Logger: logger.New("error", "text")})
}

// respValue 从响应文档中取指定键的值。
func respValue(resp bson.D, key string) any {
	for _, e := range resp {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

// TestDispatchHandshake 验证握手类命令返回 ok=1。
func TestDispatchHandshake(t *testing.T) {
	s := newTestServer(t)
	for _, cmd := range []string{"hello", "ismaster", "ping", "buildInfo", "getLastError"} {
		resp := s.DispatchCommand(bson.D{{Key: cmd, Value: 1}})
		if respValue(resp, "ok") != 1.0 {
			t.Errorf("命令 %s 期望 ok=1, 实际 %+v", cmd, resp)
		}
	}
}

// TestDispatchUnknownCommand 验证未知命令返回错误响应。
func TestDispatchUnknownCommand(t *testing.T) {
	s := newTestServer(t)
	resp := s.DispatchCommand(bson.D{{Key: "frobnicate", Value: 1}})
	if respValue(resp, "ok") != 0.0 {
		t.Errorf("期望未知命令 ok=0: %+v", resp)
	}
}

// TestDispatchInsertFind 验证 insert 与 find 命令端到端工作。
func TestDispatchInsertFind(t *testing.T) {
	s := newTestServer(t)
	insertCmd := bson.D{
		{Key: "insert", Value: "users"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{
			bson.D{{Key: "name", Value: "alice"}, {Key: "age", Value: 30}},
			bson.D{{Key: "name", Value: "bob"}, {Key: "age", Value: 25}},
		}},
	}
	resp := s.DispatchCommand(insertCmd)
	if respValue(resp, "n") != int32(2) {
		t.Fatalf("期望插入 2 条: %+v", resp)
	}

	findCmd := bson.D{
		{Key: "find", Value: "users"},
		{Key: "$db", Value: "test"},
		{Key: "filter", Value: bson.D{{Key: "age", Value: bson.D{{Key: "$gte", Value: 26}}}}},
	}
	findResp := s.DispatchCommand(findCmd)
	cursor, ok := respValue(findResp, "cursor").(bson.D)
	if !ok {
		t.Fatalf("期望返回 cursor: %+v", findResp)
	}
	batch := respValue(cursor, "firstBatch").(bson.A)
	if len(batch) != 1 {
		t.Errorf("期望 age>=26 命中 1 条, 实际 %d", len(batch))
	}
}

// TestDispatchUpdateDelete 验证 update 与 delete 命令。
func TestDispatchUpdateDelete(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{
			bson.D{{Key: "_id", Value: "1"}, {Key: "v", Value: 1}},
		}},
	})

	updateResp := s.DispatchCommand(bson.D{
		{Key: "update", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "updates", Value: bson.A{bson.D{
			{Key: "q", Value: bson.D{{Key: "_id", Value: "1"}}},
			{Key: "u", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 99}}}}},
			{Key: "multi", Value: false},
		}}},
	})
	if respValue(updateResp, "n") != int32(1) {
		t.Errorf("期望更新 1 条: %+v", updateResp)
	}

	countResp := s.DispatchCommand(bson.D{
		{Key: "count", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{{Key: "v", Value: 99}}},
	})
	if respValue(countResp, "n") != int32(1) {
		t.Errorf("期望 count=1: %+v", countResp)
	}

	deleteResp := s.DispatchCommand(bson.D{
		{Key: "delete", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "deletes", Value: bson.A{bson.D{
			{Key: "q", Value: bson.D{{Key: "_id", Value: "1"}}},
			{Key: "limit", Value: 1},
		}}},
	})
	if respValue(deleteResp, "n") != int32(1) {
		t.Errorf("期望删除 1 条: %+v", deleteResp)
	}
}

// TestInsertMissingDocuments 验证缺少 documents 字段时报错响应。
func TestInsertMissingDocuments(t *testing.T) {
	s := newTestServer(t)
	resp := s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
	})
	if respValue(resp, "ok") != 0.0 {
		t.Errorf("期望缺少 documents 时 ok=0: %+v", resp)
	}
}

// TestCodeName 覆盖 codeName 函数的所有错误码分支。
func TestCodeName(t *testing.T) {
	tests := []struct {
		code errs.Code
		want string
	}{
		{errs.CodeDuplicateKey, "DuplicateKey"},
		{errs.CodeNamespaceNotFound, "NamespaceNotFound"},
		{errs.CodeCommandNotFound, "CommandNotFound"},
		{errs.CodeBadValue, "BadValue"},
		{errs.CodeFailedToParse, "FailedToParse"},
		{errs.CodeTypeMismatch, "TypeMismatch"},
		{errs.CodeInternalError, "InternalError"}, // default 分支
	}
	for _, tc := range tests {
		got := codeName(tc.code)
		if got != tc.want {
			t.Errorf("codeName(%d) = %q, 期望 %q", tc.code, got, tc.want)
		}
	}
}
