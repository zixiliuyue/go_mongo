// Package engine 的文档解码缓存（DocCache）。
//
// 背景与动机：
//
//	全表扫描（Count / 无索引 Find / 聚合首阶段）的主导开销是对每个文档反复执行
//	bson.Unmarshal —— 相同文档在多次查询中被重复解码。DocCache 按存储 key 缓存
//	“原始字节 + 解码后的 bson.M”，命中且原始字节未变时直接复用解码结果，省去重复
//	反序列化，显著降低高频重复扫描/计数的 CPU 与 GC 开销。
//
// 正确性（关键）：
//
//	底层存储是追加日志，文档更新会写入新记录、其原始字节随之改变。DocCache 命中后
//	用 bytes.Equal 比对“缓存的原始字节”与“本次读到的原始字节”：仅当完全一致才复用
//	解码结果；否则视为文档已变更，重新解码并刷新缓存。这样即使 key 复用、内容变化，
//	也不会返回陈旧文档。
//
// 使用约束（只读共享）：
//
//	Get 返回的 bson.M 是“缓存共享实例”，可能被多个调用方同时读取，调用方绝不能
//	修改它。因此仅用于只读匹配路径（如 matcher.Match 只读文档）；任何会改写文档的
//	路径（update/delete 的 deepCopy、投影裁剪等）必须自行解码或深拷贝，不得使用本缓存。
package engine

import (
	"bytes"
	"container/list"
	"sync"

	"go.mongodb.org/mongo-driver/bson"
)

// docCacheEntry 是缓存中的一条解码结果。
type docCacheEntry struct {
	key string // 存储 key（用于 LRU 淘汰时反查）
	raw []byte // 缓存时的原始字节副本（用于失效校验）
	doc bson.M // 解码后的共享文档（只读）
}

// DocCache 是按存储 key 的 LRU 文档解码缓存，线程安全。
type DocCache struct {
	mu       sync.Mutex
	capacity int
	items    map[string]*list.Element // key -> LRU 链表节点
	lru      *list.List               // 队首=最近使用，队尾=最久未用

	hits   int64 // 命中次数（原始字节一致，复用解码结果）
	misses int64 // 未命中次数（无缓存或字节已变，需重新解码）
}

// NewDocCache 创建文档解码缓存。capacity<=0 表示不启用（GetOrDecode 恒重新解码）。
func NewDocCache(capacity int) *DocCache {
	if capacity < 0 {
		capacity = 0
	}
	return &DocCache{
		capacity: capacity,
		items:    make(map[string]*list.Element),
		lru:      list.New(),
	}
}

// GetOrDecode 返回 key 对应 raw 的解码文档：
//   - 缓存命中且 raw 与缓存字节一致：直接复用共享的 bson.M（省去 Unmarshal）；
//   - 未命中或 raw 已变：重新 bson.Unmarshal，刷新缓存后返回。
//
// 返回的 bson.M 为只读共享实例，调用方不得修改（见文件头“只读共享”约束）。
// 当缓存未启用（capacity==0）时始终重新解码，不缓存。
func (dc *DocCache) GetOrDecode(key string, raw []byte) (bson.M, error) {
	if dc == nil || dc.capacity == 0 {
		var doc bson.M
		if err := bson.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		return doc, nil
	}

	dc.mu.Lock()
	if elem, ok := dc.items[key]; ok {
		entry := elem.Value.(*docCacheEntry)
		// 失效校验：原始字节完全一致才复用解码结果。
		if bytes.Equal(entry.raw, raw) {
			dc.lru.MoveToFront(elem)
			dc.hits++
			doc := entry.doc
			dc.mu.Unlock()
			return doc, nil
		}
		// 字节已变：淘汰旧条目，落到下方重新解码。
		dc.removeElem(elem)
	}
	dc.misses++
	dc.mu.Unlock()

	// 锁外解码，避免持锁做重活。
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}

	// 存入缓存：复制 raw 以防调用方复用底层缓冲。
	rawCopy := make([]byte, len(raw))
	copy(rawCopy, raw)
	dc.mu.Lock()
	// 双检：可能已被其它 goroutine 填充，覆盖为最新即可。
	if elem, ok := dc.items[key]; ok {
		elem.Value = &docCacheEntry{key: key, raw: rawCopy, doc: doc}
		dc.lru.MoveToFront(elem)
	} else {
		dc.evictIfNeeded()
		elem := dc.lru.PushFront(&docCacheEntry{key: key, raw: rawCopy, doc: doc})
		dc.items[key] = elem
	}
	dc.mu.Unlock()
	return doc, nil
}

// Invalidate 主动使某个 key 的缓存失效（写路径更新/删除文档后调用，保证一致性）。
func (dc *DocCache) Invalidate(key string) {
	if dc == nil || dc.capacity == 0 {
		return
	}
	dc.mu.Lock()
	if elem, ok := dc.items[key]; ok {
		dc.removeElem(elem)
	}
	dc.mu.Unlock()
}

// evictIfNeeded 在容量已满时淘汰最久未用条目。调用方需持有 dc.mu。
func (dc *DocCache) evictIfNeeded() {
	for dc.lru.Len() >= dc.capacity {
		tail := dc.lru.Back()
		if tail == nil {
			return
		}
		dc.removeElem(tail)
	}
}

// removeElem 从链表与索引中移除一个节点。调用方需持有 dc.mu。
func (dc *DocCache) removeElem(elem *list.Element) {
	dc.lru.Remove(elem)
	entry := elem.Value.(*docCacheEntry)
	delete(dc.items, entry.key)
}

// Stats 返回缓存命中/未命中统计与当前大小。
func (dc *DocCache) Stats() (hits, misses int64, size int) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	return dc.hits, dc.misses, dc.lru.Len()
}
