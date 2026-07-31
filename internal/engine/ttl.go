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
	"bytes"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/storage"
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
//
// 性能设计（相较早期实现的关键优化）：
//
//	早期实现先 Find 全表（O(n)），再对每个过期文档调用 DeleteOne({_id})，而彼时
//	DeleteOne 又是一次全表扫描 —— 整体退化为 O(k·n)（k 为过期文档数）。
//	本实现仅做一次底层扫描，在扫描回调内就地判定过期并直接按“扫描得到的存储 key”
//	删除、同步维护二级索引与 oplog，复杂度降为 O(n)，且不产生逐条重复扫描/解码。
func (c *Collection) reapTTL(field string, expireAfter int, now time.Time) (int, error) {
	// 从节点只读：不执行回收（写保护），返回 0。
	if err := c.engine.checkWritable(); err != nil {
		return 0, nil
	}
	cutoff := now.Add(-time.Duration(expireAfter) * time.Second)
	prefix := c.prefix()

	// 第一遍：单次扫描收集过期文档及其存储 key（不在扫描回调内改写存储，避免遍历期修改）。
	type expiredDoc struct {
		doc bson.M
		key []byte
	}
	var expired []expiredDoc
	err := c.engine.store.Scan(func(kv storage.KeyValue) error {
		if !bytes.HasPrefix(kv.Key, prefix) {
			return nil
		}
		var doc bson.M
		if err := bson.Unmarshal(kv.Value, &doc); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "TTL 扫描时文档反序列化失败")
		}
		t, ok := docFieldTime(doc, field)
		if !ok {
			return nil // 字段缺失或非时间类型：不过期（MongoDB 语义）
		}
		if t.Before(cutoff) {
			k := make([]byte, len(kv.Key))
			copy(k, kv.Key)
			expired = append(expired, expiredDoc{doc: doc, key: k})
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	// 第二遍：按已知主键直接删除，O(1)/条，并维护索引与变更事件。
	deleted := 0
	for _, ed := range expired {
		if derr := c.engine.store.Delete(ed.key); derr != nil {
			return deleted, derr
		}
		c.engine.indexes.onDelete(c.namespace, ed.doc, string(ed.key))
		c.engine.recordOplog(opDelete, c.namespace, deepCopyDoc(ed.doc))
		deleted++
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
