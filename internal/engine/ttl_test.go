// Package engine 的 TTL 自动过期测试。
package engine

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// TestTTLReapExpired 验证 ReapExpired 删除过期文档、保留未过期文档。
func TestTTLReapExpired(t *testing.T) {
	coll := newTestCollection(t)
	now := time.Now()

	// 一条 2 小时前创建、一条刚创建。
	if _, err := coll.InsertOne(bson.M{"_id": "old", "createdAt": now.Add(-2 * time.Hour)}); err != nil {
		t.Fatalf("插入失败: %v", err)
	}
	if _, err := coll.InsertOne(bson.M{"_id": "fresh", "createdAt": now}); err != nil {
		t.Fatalf("插入失败: %v", err)
	}

	// TTL 索引：createdAt 字段，过期 3600 秒（1 小时）。
	if err := coll.CreateTTLIndex("createdAt_ttl", IndexKey{Field: "createdAt", Order: 1}, 3600); err != nil {
		t.Fatalf("建 TTL 索引失败: %v", err)
	}

	n, err := coll.engine.ReapExpired(now)
	if err != nil {
		t.Fatalf("回收失败: %v", err)
	}
	if n != 1 {
		t.Errorf("期望回收 1 条过期文档，实际 %d", n)
	}
	// old 应被删除，fresh 保留。
	if doc, _ := coll.FindOne(bson.M{"_id": "old"}); doc != nil {
		t.Error("过期文档 old 应被删除")
	}
	if doc, _ := coll.FindOne(bson.M{"_id": "fresh"}); doc == nil {
		t.Error("未过期文档 fresh 应保留")
	}
}

// TestTTLIgnoresNonTimeField 验证字段缺失或非时间类型不会被回收。
func TestTTLIgnoresNonTimeField(t *testing.T) {
	coll := newTestCollection(t)
	now := time.Now()
	coll.InsertOne(bson.M{"_id": "a", "createdAt": "not-a-time"})
	coll.InsertOne(bson.M{"_id": "b"}) // 字段缺失
	if err := coll.CreateTTLIndex("createdAt_ttl", IndexKey{Field: "createdAt", Order: 1}, 1); err != nil {
		t.Fatalf("建 TTL 索引失败: %v", err)
	}
	n, err := coll.engine.ReapExpired(now)
	if err != nil {
		t.Fatalf("回收失败: %v", err)
	}
	if n != 0 {
		t.Errorf("非时间字段/缺失字段不应被回收，实际删除 %d", n)
	}
}

// TestTTLIndexRejectsCompound 验证 TTL 索引不支持复合字段。
func TestTTLIndexRejectsCompound(t *testing.T) {
	coll := newTestCollection(t)
	err := coll.engine.indexes.create(coll.namespace, "x", []IndexKey{
		{Field: "a", Order: 1}, {Field: "b", Order: 1},
	}, 60, true, coll.backfillIndex)
	if err == nil {
		t.Error("TTL 复合索引应报错")
	}
}

// TestTTLIndexListed 验证 TTL 索引在 ListIndexes 中带 ExpireAfter。
func TestTTLIndexListed(t *testing.T) {
	coll := newTestCollection(t)
	if err := coll.CreateTTLIndex("ttl1", IndexKey{Field: "at", Order: 1}, 120); err != nil {
		t.Fatalf("建 TTL 索引失败: %v", err)
	}
	for _, info := range coll.ListIndexes() {
		if info.Name == "ttl1" {
			if info.ExpireAfter != 120 {
				t.Errorf("期望 ExpireAfter=120，实际 %d", info.ExpireAfter)
			}
			return
		}
	}
	t.Error("未找到 ttl1 索引")
}
