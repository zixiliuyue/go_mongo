// Package server 的 backup/restore 命令处理器测试。
package server

import (
	"path/filepath"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
)

// newBackupTestServer 构造一个带独立存储的服务器与引擎。
func newBackupTestServer(t *testing.T) *Server {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return New(Options{Engine: engine.New(store, nil), Logger: logger.New("error", "text")})
}

// respOK 断言响应 ok==1 并返回响应；否则致命。
func respOK(t *testing.T, resp bson.D) bson.D {
	t.Helper()
	for _, e := range resp {
		if e.Key == "ok" {
			if v, _ := e.Value.(float64); v == 1.0 {
				return resp
			}
		}
	}
	t.Fatalf("响应非 ok: %+v", resp)
	return nil
}

// TestBackupRestoreCommands 验证 backup/restore 命令端到端可用。
func TestBackupRestoreCommands(t *testing.T) {
	srv := newBackupTestServer(t)
	// 预置数据。
	coll := srv.engine.Collection("db.t")
	for i := 0; i < 10; i++ {
		coll.InsertOne(bson.M{"_id": i, "v": i})
	}

	path := filepath.Join(t.TempDir(), "dump.godb")

	// backup。
	resp := srv.dispatch(&connContext{}, bson.D{
		{Key: "backup", Value: 1},
		{Key: "out", Value: path},
		{Key: "$db", Value: "admin"},
	})
	respOK(t, resp)

	// 恢复到另一台服务器。
	srv2 := newBackupTestServer(t)
	resp2 := srv2.dispatch(&connContext{}, bson.D{
		{Key: "restore", Value: 1},
		{Key: "in", Value: path},
		{Key: "$db", Value: "admin"},
	})
	respOK(t, resp2)

	// 校验数据已恢复。
	if n, _ := srv2.engine.Collection("db.t").Count(bson.M{}); n != 10 {
		t.Fatalf("恢复后应有 10 文档，实际 %d", n)
	}
}

// TestBackupCommandMissingOut 验证缺少 out 参数返回错误。
func TestBackupCommandMissingOut(t *testing.T) {
	srv := newBackupTestServer(t)
	resp := srv.dispatch(&connContext{}, bson.D{
		{Key: "backup", Value: 1},
		{Key: "$db", Value: "admin"},
	})
	if isOKResponse(resp) {
		t.Fatal("缺少 out 应返回错误")
	}
}

// TestRestoreCommandMissingFile 验证恢复不存在的文件返回错误。
func TestRestoreCommandMissingFile(t *testing.T) {
	srv := newBackupTestServer(t)
	resp := srv.dispatch(&connContext{}, bson.D{
		{Key: "restore", Value: 1},
		{Key: "in", Value: "/nonexistent/path/dump.godb"},
		{Key: "$db", Value: "admin"},
	})
	if isOKResponse(resp) {
		t.Fatal("恢复不存在的文件应返回错误")
	}
}

// isOKResponse 判断响应是否 ok==1。
func isOKResponse(resp bson.D) bool {
	for _, e := range resp {
		if e.Key == "ok" {
			v, _ := e.Value.(float64)
			return v == 1.0
		}
	}
	return false
}
