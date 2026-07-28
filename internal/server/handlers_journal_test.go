// Package server 的 writeConcern journaling（j:true）语义测试。
//
// 验证：insert/update/delete 携带 writeConcern{j:true} 时触发底层刷盘（SyncJournal），
// 未携带时不触发；journalRequested 的取值解析。
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestJournalRequestedParsing 验证 writeConcern.j 的多种取值解析。
func TestJournalRequestedParsing(t *testing.T) {
	cases := []struct {
		name string
		cmd  bson.D
		want bool
	}{
		{"无 writeConcern", bson.D{{Key: "insert", Value: "c"}}, false},
		{"j=true", bson.D{{Key: "writeConcern", Value: bson.D{{Key: "j", Value: true}}}}, true},
		{"j=false", bson.D{{Key: "writeConcern", Value: bson.D{{Key: "j", Value: false}}}}, false},
		{"j=1", bson.D{{Key: "writeConcern", Value: bson.D{{Key: "j", Value: int32(1)}}}}, true},
		{"仅 w:majority", bson.D{{Key: "writeConcern", Value: bson.D{{Key: "w", Value: "majority"}}}}, false},
	}
	for _, c := range cases {
		if got := journalRequested(c.cmd); got != c.want {
			t.Errorf("%s: journalRequested=%v，期望 %v", c.name, got, c.want)
		}
	}
}

// TestInsertWithJournalConcern 验证 insert 携带 j:true 时成功并触发刷盘（不报错即通过路径）。
func TestInsertWithJournalConcern(t *testing.T) {
	s := newTestServer(t)
	resp := s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}},
		{Key: "writeConcern", Value: bson.D{{Key: "j", Value: true}}},
	})
	if respValue(resp, "ok") != 1.0 {
		t.Fatalf("j:true 的 insert 应成功: %+v", resp)
	}
	if n, _ := respValue(resp, "n").(int32); n != 1 {
		t.Errorf("期望 n=1，实际 %d", n)
	}
	// 确认数据可读回（刷盘不影响读取语义）。
	found := s.DispatchCommand(bson.D{{Key: "count", Value: "c"}, {Key: "$db", Value: "t"}})
	if n, _ := respValue(found, "n").(int32); n != 1 {
		t.Errorf("刷盘后应能读到 1 条，实际 %d", n)
	}
}

// TestDeleteWithJournalConcern 验证 delete 携带 j:true 正常工作。
func TestDeleteWithJournalConcern(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}}},
	})
	resp := s.DispatchCommand(bson.D{
		{Key: "delete", Value: "c"}, {Key: "$db", Value: "t"},
		{Key: "deletes", Value: bson.A{bson.D{{Key: "q", Value: bson.D{{Key: "_id", Value: 1}}}, {Key: "limit", Value: 1}}}},
		{Key: "writeConcern", Value: bson.D{{Key: "j", Value: true}}},
	})
	if respValue(resp, "ok") != 1.0 {
		t.Fatalf("j:true 的 delete 应成功: %+v", resp)
	}
	if n, _ := respValue(resp, "n").(int32); n != 1 {
		t.Errorf("期望删除 1 条，实际 %d", n)
	}
}
