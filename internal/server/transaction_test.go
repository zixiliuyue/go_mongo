// Package server 的多文档事务命令端到端测试。
//
// 覆盖：startTransaction/commit 生效、abort 回滚、事务内命令路由（autocommit:false）、
// 无活跃事务时 commit/abort 报错、以及会话 key 解析。
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// lsidValue 构造一个用于测试的逻辑会话 lsid 值。
func lsidValue(id string) bson.D {
	return bson.D{{Key: "id", Value: id}}
}

// TestServerTransactionCommit 验证事务命令端到端提交后数据可见。
func TestServerTransactionCommit(t *testing.T) {
	s := newTestServer(t)
	lsid := lsidValue("s1")

	// 开启事务。
	if v := respValue(s.DispatchCommand(bson.D{
		{Key: "startTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
	}), "ok"); v != 1.0 {
		t.Fatal("startTransaction 应成功")
	}

	// 事务内插入（autocommit:false）。
	insertResp := s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "lsid", Value: lsid},
		{Key: "autocommit", Value: false},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: "x"}, {Key: "v", Value: 1}}}},
	})
	if respValue(insertResp, "n") != int32(1) {
		t.Fatalf("事务内插入应返回 n=1: %+v", insertResp)
	}

	// 提交前，非事务读取应看不到数据。
	if cnt := countDocs(s); cnt != 0 {
		t.Fatalf("提交前非事务应不可见，实际 %d", cnt)
	}

	// 提交。
	if v := respValue(s.DispatchCommand(bson.D{
		{Key: "commitTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
	}), "ok"); v != 1.0 {
		t.Fatal("commitTransaction 应成功")
	}
	if cnt := countDocs(s); cnt != 1 {
		t.Fatalf("提交后应可见 1 条，实际 %d", cnt)
	}
	if s.txns.count() != 0 {
		t.Fatal("提交后活跃事务应清零")
	}
}

// TestServerTransactionAbort 验证事务命令端到端中止后数据被回滚。
func TestServerTransactionAbort(t *testing.T) {
	s := newTestServer(t)
	lsid := lsidValue("s2")
	s.DispatchCommand(bson.D{{Key: "startTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid}})
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
		{Key: "autocommit", Value: false},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: "y"}}}},
	})
	if v := respValue(s.DispatchCommand(bson.D{
		{Key: "abortTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
	}), "ok"); v != 1.0 {
		t.Fatal("abortTransaction 应成功")
	}
	if cnt := countDocs(s); cnt != 0 {
		t.Fatalf("中止后应无数据，实际 %d", cnt)
	}
}

// TestServerTransactionNoActive 验证无活跃事务时 commit/abort 报错。
func TestServerTransactionNoActive(t *testing.T) {
	s := newTestServer(t)
	if respValue(s.DispatchCommand(bson.D{{Key: "commitTransaction", Value: 1}, {Key: "$db", Value: "test"}}), "ok") != 0.0 {
		t.Fatal("无事务 commit 应报错")
	}
	if respValue(s.DispatchCommand(bson.D{{Key: "abortTransaction", Value: 1}, {Key: "$db", Value: "test"}}), "ok") != 0.0 {
		t.Fatal("无事务 abort 应报错")
	}
}

// TestServerTransactionDoubleBegin 验证同一会话重复开启事务报错。
func TestServerTransactionDoubleBegin(t *testing.T) {
	s := newTestServer(t)
	lsid := lsidValue("s3")
	s.DispatchCommand(bson.D{{Key: "startTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid}})
	resp := s.DispatchCommand(bson.D{{Key: "startTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid}})
	if respValue(resp, "ok") != 0.0 {
		t.Fatal("重复开启事务应报错")
	}
}

// TestServerTransactionReadWriteRouting 验证事务内 find/update/delete 命令被正确路由。
func TestServerTransactionReadWriteRouting(t *testing.T) {
	s := newTestServer(t)
	lsid := lsidValue("rw")
	s.DispatchCommand(bson.D{{Key: "startTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid}})

	// 事务内插入两条。
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
		{Key: "autocommit", Value: false},
		{Key: "documents", Value: bson.A{
			bson.D{{Key: "_id", Value: 1}, {Key: "v", Value: 1}},
			bson.D{{Key: "_id", Value: 2}, {Key: "v", Value: 2}},
		}},
	})

	// 事务内 find（读己之写）应看到 2 条。
	findResp := s.DispatchCommand(bson.D{
		{Key: "find", Value: "c"}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
		{Key: "autocommit", Value: false},
		{Key: "filter", Value: bson.D{}},
	})
	cursor := respValue(findResp, "cursor").(bson.D)
	if len(respValue(cursor, "firstBatch").(bson.A)) != 2 {
		t.Fatalf("事务内 find 应看到 2 条: %+v", cursor)
	}

	// 事务内 update。
	updResp := s.DispatchCommand(bson.D{
		{Key: "update", Value: "c"}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
		{Key: "autocommit", Value: false},
		{Key: "updates", Value: bson.A{bson.D{
			{Key: "q", Value: bson.D{{Key: "_id", Value: 1}}},
			{Key: "u", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "v", Value: 99}}}}},
		}}},
	})
	if respValue(updResp, "n") != int32(1) {
		t.Fatalf("事务内 update 应返回 n=1: %+v", updResp)
	}

	// 事务内 delete 一条。
	delResp := s.DispatchCommand(bson.D{
		{Key: "delete", Value: "c"}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
		{Key: "autocommit", Value: false},
		{Key: "deletes", Value: bson.A{bson.D{{Key: "q", Value: bson.D{{Key: "_id", Value: 2}}}, {Key: "limit", Value: 1}}}},
	})
	if respValue(delResp, "n") != int32(1) {
		t.Fatalf("事务内 delete 应返回 n=1: %+v", delResp)
	}

	// 提交后：应只剩 _id=1（v=99）。
	s.DispatchCommand(bson.D{{Key: "commitTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid}})
	if countDocs(s) != 1 {
		t.Fatalf("提交后应剩 1 条，实际 %d", countDocs(s))
	}
}

// TestServerTransactionUnsupportedCommand 验证事务内不支持的命令返回错误。
func TestServerTransactionUnsupportedCommand(t *testing.T) {
	s := newTestServer(t)
	lsid := lsidValue("unsup")
	s.DispatchCommand(bson.D{{Key: "startTransaction", Value: 1}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid}})
	resp := s.DispatchCommand(bson.D{
		{Key: "count", Value: "c"}, {Key: "$db", Value: "test"}, {Key: "lsid", Value: lsid},
		{Key: "autocommit", Value: false},
	})
	if respValue(resp, "ok") != 0.0 {
		t.Fatalf("事务内 count 应报不支持: %+v", resp)
	}
}

// countDocs 通过非事务 find 统计 test.c 集合的文档数。
func countDocs(s *Server) int {
	resp := s.DispatchCommand(bson.D{
		{Key: "count", Value: "c"}, {Key: "$db", Value: "test"},
		{Key: "query", Value: bson.D{}},
	})
	if n, ok := respValue(resp, "n").(int32); ok {
		return int(n)
	}
	return -1
}
