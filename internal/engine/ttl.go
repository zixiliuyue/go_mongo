// Package engine 的 TTL（Time-To-Live）自动过期实现。
//
// TTL 索引针对单个“时间字段”声明 expireAfterSeconds：当文档该字段的时间值
// 加上过期秒数早于当前时间时，文档被判定为过期。引擎提供 ReapExpired 由后台
// 协程周期性调用，扫描各 TTL 集合并删除过期文档（复用 DeleteMany 语义，
// 同时维护二级索引）。
//
// 设计取舍：本实现以“扫描 + 逐条删除”回收，未做基于有序索引的增量回收，
// 适合中小规模数据集；回收周期由服务器后台协程控制。
package engine

import (
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ttlIndexSpec 描述一个 TTL 索引的回收所需信息。
type ttlIndexSpec struct {
	ns          string
	field       string
	expireAfter int
}

// ttlIndexes 返回当前所有 TTL 索引的规格快照（并发安全）。
func (m *indexManager) ttlIndexes() []ttlIndexSpec {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var specs []ttlIndexSpec
	for ns, idxs := range m.byNS {
		for _, idx := range idxs {
			if idx.expireAfter > 0 && len(idx.keys) == 1 {
				specs = append(specs, ttlIndexSpec{ns: ns, field: idx.keys[0].Field, expireAfter: idx.expireAfter})
			}
		}
	}
	return specs
}

// ReapExpired 扫描所有 TTL 索引对应集合，删除已过期文档，返回删除总数。
// 供后台协程周期性调用。now 作为判定基准时间，便于测试注入。
func (e *Engine) ReapExpired(now time.Time) (int, error) {
	total := 0
	for _, spec := range e.indexes.ttlIndexes() {
		coll := e.Collection(spec.ns)
		n, err := coll.reapTTL(spec.field, spec.expireAfter, now)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// reapTTL 删除集合中“字段时间值 + expireAfter < now”的文档。
func (c *Collection) reapTTL(field string, expireAfter int, now time.Time) (int, error) {
	docs, err := c.Find(bson.M{}, 0)
	if err != nil {
		return 0, err
	}
	deleted := 0
	cutoff := now.Add(-time.Duration(expireAfter) * time.Second)
	for _, doc := range docs {
		t, ok := docFieldTime(doc, field)
		if !ok {
			continue // 字段缺失或非时间类型：不过期（MongoDB 语义）
		}
		if t.Before(cutoff) {
			id := doc["_id"]
			n, derr := c.DeleteOne(bson.M{"_id": id})
			if derr != nil {
				return deleted, derr
			}
			deleted += n
		}
	}
	return deleted, nil
}

// docFieldTime 从文档字段提取时间值，兼容 time.Time 与 BSON primitive.DateTime。
func docFieldTime(doc bson.M, field string) (time.Time, bool) {
	v, ok := doc[field]
	if !ok {
		return time.Time{}, false
	}
	switch t := v.(type) {
	case time.Time:
		return t, true
	case primitive.DateTime:
		return t.Time(), true
	default:
		return time.Time{}, false
	}
}
