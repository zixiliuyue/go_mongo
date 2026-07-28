// Package server 的索引管理命令（createIndexes/listIndexes/dropIndexes）单元测试。
//
// 覆盖内容：
//   - createIndexes 端到端创建并返回 numIndexesBefore/After
//   - listIndexes 返回索引定义
//   - dropIndexes 按名删除与 "*" 全删
//   - 非法参数与删除不存在索引的错误处理
//   - 默认索引名生成
package server

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestCreateAndListIndexes 验证创建后可通过 listIndexes 查到索引。
func TestCreateAndListIndexes(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: bson.A{
			bson.D{
				{Key: "key", Value: bson.D{{Key: "city", Value: 1}}},
				{Key: "name", Value: "city_1"},
			},
		}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("创建索引应成功: %+v", r)
	}
	if respValue(r, "numIndexesAfter") != int32(1) {
		t.Errorf("期望 numIndexesAfter=1: %+v", r)
	}

	lr := s.DispatchCommand(bson.D{
		{Key: "listIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
	})
	cursor := respValue(lr, "cursor").(bson.D)
	batch := respValue(cursor, "firstBatch").(bson.A)
	if len(batch) != 1 {
		t.Fatalf("期望 1 个索引: %+v", batch)
	}
	idx := batch[0].(bson.D)
	if respValue(idx, "name") != "city_1" {
		t.Errorf("索引名应为 city_1: %+v", idx)
	}
}

// TestCreateIndexDefaultName 验证未指定 name 时自动生成默认索引名。
func TestCreateIndexDefaultName(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: bson.A{
			bson.D{{Key: "key", Value: bson.D{{Key: "a", Value: 1}, {Key: "b", Value: -1}}}},
		}},
	})
	lr := s.DispatchCommand(bson.D{
		{Key: "listIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
	})
	batch := respValue(respValue(lr, "cursor").(bson.D), "firstBatch").(bson.A)
	idx := batch[0].(bson.D)
	if respValue(idx, "name") != "a_1_b_-1" {
		t.Errorf("默认索引名应为 a_1_b_-1: %+v", idx)
	}
}

// TestDropIndexByName 验证按名删除索引。
func TestDropIndexByName(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: bson.A{
			bson.D{{Key: "key", Value: bson.D{{Key: "k", Value: 1}}}, {Key: "name", Value: "k_1"}},
		}},
	})
	r := s.DispatchCommand(bson.D{
		{Key: "dropIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "index", Value: "k_1"},
	})
	if respValue(r, "ok") != 1.0 {
		t.Errorf("删除索引应成功: %+v", r)
	}
	// 删除不存在的索引应报错。
	r2 := s.DispatchCommand(bson.D{
		{Key: "dropIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "index", Value: "k_1"},
	})
	if respValue(r2, "ok") != 0.0 {
		t.Errorf("删除不存在索引应报错: %+v", r2)
	}
}

// TestDropAllIndexes 验证 index="*" 删除全部索引。
func TestDropAllIndexes(t *testing.T) {
	s := newTestServer(t)
	s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: bson.A{
			bson.D{{Key: "key", Value: bson.D{{Key: "a", Value: 1}}}, {Key: "name", Value: "a_1"}},
			bson.D{{Key: "key", Value: bson.D{{Key: "b", Value: 1}}}, {Key: "name", Value: "b_1"}},
		}},
	})
	r := s.DispatchCommand(bson.D{
		{Key: "dropIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "index", Value: "*"},
	})
	if respValue(r, "ok") != 1.0 {
		t.Errorf("删除全部索引应成功: %+v", r)
	}
	lr := s.DispatchCommand(bson.D{
		{Key: "listIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
	})
	batch := respValue(respValue(lr, "cursor").(bson.D), "firstBatch").(bson.A)
	if len(batch) != 0 {
		t.Errorf("删除全部后应无索引: %+v", batch)
	}
}

// TestCreateIndexesBadArgs 验证非法 indexes / key 参数报错。
func TestCreateIndexesBadArgs(t *testing.T) {
	s := newTestServer(t)
	// indexes 非数组。
	r := s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: 1},
	})
	if respValue(r, "ok") != 0.0 {
		t.Error("indexes 非数组应报错")
	}
	// key 缺失。
	r2 := s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: bson.A{bson.D{{Key: "name", Value: "x"}}}},
	})
	if respValue(r2, "ok") != 0.0 {
		t.Error("缺少 key 应报错")
	}
}

// TestIndexEndToEndQuery 验证建索引后 find 查询端到端正确返回。
func TestIndexEndToEndQuery(t *testing.T) {
	s := newTestServer(t)
	insertDocs := bson.A{
		bson.D{{Key: "city", Value: "北京"}, {Key: "n", Value: 1}},
		bson.D{{Key: "city", Value: "上海"}, {Key: "n", Value: 2}},
		bson.D{{Key: "city", Value: "北京"}, {Key: "n", Value: 3}},
	}
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: insertDocs},
	})
	s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: bson.A{
			bson.D{{Key: "key", Value: bson.D{{Key: "city", Value: 1}}}, {Key: "name", Value: "city_1"}},
		}},
	})

	r := s.DispatchCommand(bson.D{
		{Key: "find", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "filter", Value: bson.D{{Key: "city", Value: "北京"}}},
	})
	batch := respValue(respValue(r, "cursor").(bson.D), "firstBatch").(bson.A)
	if len(batch) != 2 {
		t.Errorf("索引查询应命中 2 条北京文档: %+v", batch)
	}
}

// TestCreateTTLIndex 验证 createIndexes 携带 expireAfterSeconds 时创建 TTL 索引，
// 并在 listIndexes 中返回 expireAfterSeconds。
func TestCreateTTLIndex(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "createIndexes", Value: "sessions"},
		{Key: "$db", Value: "test"},
		{Key: "indexes", Value: bson.A{
			bson.D{
				{Key: "key", Value: bson.D{{Key: "createdAt", Value: 1}}},
				{Key: "name", Value: "ttl"},
				{Key: "expireAfterSeconds", Value: 3600},
			},
		}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("创建 TTL 索引应成功: %+v", r)
	}

	lr := s.DispatchCommand(bson.D{{Key: "listIndexes", Value: "sessions"}, {Key: "$db", Value: "test"}})
	batch := respValue(respValue(lr, "cursor").(bson.D), "firstBatch").(bson.A)
	idx := batch[0].(bson.D)
	if respValue(idx, "expireAfterSeconds") != int32(3600) {
		t.Errorf("期望 expireAfterSeconds=3600: %+v", idx)
	}
}
