// Package server 的运维与元数据命令测试。
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// seedMetaDocs 在 t 库的 c1/c2 集合插入文档，供元命令测试。
func seedMetaDocs(s *Server) {
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c1"}, {Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}, bson.D{{Key: "a", Value: 2}}}},
	})
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c2"}, {Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "b", Value: 1}}}},
	})
}

// TestListCollections 验证 listCollections 返回当前库的集合。
func TestListCollections(t *testing.T) {
	s := newTestServer(t)
	seedMetaDocs(s)
	r := s.DispatchCommand(bson.D{{Key: "listCollections", Value: 1}, {Key: "$db", Value: "t"}})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("listCollections 应成功: %+v", r)
	}
	cursor, _ := respValue(r, "cursor").(bson.D)
	batch, _ := respValue(cursor, "firstBatch").(bson.A)
	if len(batch) != 2 {
		t.Errorf("期望 2 个集合，实际 %d", len(batch))
	}
}

// TestListDatabases 验证 listDatabases 返回数据库列表。
func TestListDatabases(t *testing.T) {
	s := newTestServer(t)
	seedMetaDocs(s)
	r := s.DispatchCommand(bson.D{{Key: "listDatabases", Value: 1}, {Key: "$db", Value: "admin"}})
	dbs, _ := respValue(r, "databases").(bson.A)
	found := false
	for _, d := range dbs {
		if doc, ok := d.(bson.D); ok {
			if name, _ := respValue(doc, "name").(string); name == "t" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("databases 应包含 t 库: %+v", dbs)
	}
}

// TestDBStats 验证 dbStats 聚合当前库的集合数与文档数。
func TestDBStats(t *testing.T) {
	s := newTestServer(t)
	seedMetaDocs(s)
	r := s.DispatchCommand(bson.D{{Key: "dbStats", Value: 1}, {Key: "$db", Value: "t"}})
	if c, _ := respValue(r, "collections").(int32); c != 2 {
		t.Errorf("期望 collections=2，实际 %d", c)
	}
	if o, _ := respValue(r, "objects").(int32); o != 3 {
		t.Errorf("期望 objects=3，实际 %d", o)
	}
}

// TestCollStats 验证 collStats 返回集合文档数。
func TestCollStats(t *testing.T) {
	s := newTestServer(t)
	seedMetaDocs(s)
	r := s.DispatchCommand(bson.D{{Key: "collStats", Value: "c1"}, {Key: "$db", Value: "t"}})
	if c, _ := respValue(r, "count").(int32); c != 2 {
		t.Errorf("期望 count=2，实际 %d", c)
	}
}

// TestServerStatus 验证 serverStatus 返回 opcounters。
func TestServerStatus(t *testing.T) {
	s := newTestServer(t)
	seedMetaDocs(s)
	r := s.DispatchCommand(bson.D{{Key: "serverStatus", Value: 1}, {Key: "$db", Value: "admin"}})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("serverStatus 应成功: %+v", r)
	}
	oc, ok := respValue(r, "opcounters").(bson.D)
	if !ok {
		t.Fatal("应包含 opcounters")
	}
	if ins, _ := respValue(oc, "insert").(int64); ins < 2 {
		t.Errorf("insert 计数应 >=2，实际 %d", ins)
	}
}

// TestCreateAndDrop 验证 create 惰性成功、drop 清除集合文档。
func TestCreateAndDrop(t *testing.T) {
	s := newTestServer(t)
	seedMetaDocs(s)

	if respValue(s.DispatchCommand(bson.D{{Key: "create", Value: "c3"}, {Key: "$db", Value: "t"}}), "ok") != 1.0 {
		t.Error("create 应成功")
	}

	// drop c1 后其文档应清空。
	if respValue(s.DispatchCommand(bson.D{{Key: "drop", Value: "c1"}, {Key: "$db", Value: "t"}}), "ok") != 1.0 {
		t.Fatal("drop 应成功")
	}
	cnt := s.DispatchCommand(bson.D{{Key: "count", Value: "c1"}, {Key: "$db", Value: "t"}})
	if n, _ := respValue(cnt, "n").(int32); n != 0 {
		t.Errorf("drop 后 c1 应为空，实际 count=%d", n)
	}
	// c2 不受影响。
	cnt2 := s.DispatchCommand(bson.D{{Key: "count", Value: "c2"}, {Key: "$db", Value: "t"}})
	if n, _ := respValue(cnt2, "n").(int32); n != 1 {
		t.Errorf("c2 不应受影响，实际 count=%d", n)
	}
}

// TestMetaBadArguments 覆盖元命令的缺参错误。
func TestMetaBadArguments(t *testing.T) {
	s := newTestServer(t)
	if respValue(s.DispatchCommand(bson.D{{Key: "drop", Value: ""}, {Key: "$db", Value: "t"}}), "ok") != 0.0 {
		t.Error("drop 缺集合名应报错")
	}
	if respValue(s.DispatchCommand(bson.D{{Key: "collStats", Value: ""}, {Key: "$db", Value: "t"}}), "ok") != 0.0 {
		t.Error("collStats 缺集合名应报错")
	}
}
