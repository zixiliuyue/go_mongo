// Package engine 的查询计划缓存（PlanCache）。
//
// 背景与动机：
//
//	compileFilter 在每次 Find/Update/Delete 时都被调用，将 bson.M 过滤条件编译为
//	query.Matcher（内部构造条件树）。对于相同结构的重复查询（如持续按某 _id 或某
//	字段轮询），缓存编译产物可避免重复的 map 构造、条件解析与树构建，降低高频查询
//	的 CPU 与 GC 开销。
//
// 设计：
//   - 基于有序 map 的 LRU 缓存：写入时把新条目放到队尾；缓存满时淘汰队首（最久未用）；
//   - 缓存键为 filter 的 BSON 哈希（xxhash 或 CRC32），未引入外部哈希库；
//   - 容量可在引擎创建时配置；默认 0 表示不启用缓存（保持既有行为）；
//   - 线程安全：读写通过互斥锁保护并发安全。
//
// 适用场景：高频重复查询（如仪表盘、轮询、批量 upsert 的匹配条件）。
// 不适用：一次性查询（只会浪费一次缓存槽位）。
package engine

import (
	"container/list"
	"hash/crc32"
	"sync"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/query"
)

// filterHash 计算 bson.M 过滤条件的哈希值，用作缓存键。
// 将 filter 转为 BSON 字节后取 CRC32（碰撞概率低，适合中等规模缓存）。
func filterHash(filter bson.M) uint64 {
	raw, _ := bson.Marshal(filter)
	return uint64(crc32.ChecksumIEEE(raw))
}

// planCacheEntry 是缓存中的一条编译计划。
type planCacheEntry struct {
	matcher *query.Matcher
	err     error
}

// PlanCache 是 LRU 查询计划缓存，按 filter 哈希缓存编译后的 Matcher。
type PlanCache struct {
	mu       sync.Mutex
	capacity int
	cache    map[uint64]*list.Element // 哈希 -> 链表节点
	lru      *list.List               // 链表头 = 最近使用，链表尾 = 最久未用
	// 统计
	hits   int64
	misses int64
}

// NewPlanCache 创建查询计划缓存。
// capacity<=0 表示不缓存（所有操作退化为编译）。
func NewPlanCache(capacity int) *PlanCache {
	if capacity <= 0 {
		capacity = 0
	}
	return &PlanCache{
		capacity: capacity,
		cache:    make(map[uint64]*list.Element),
		lru:      list.New(),
	}
}

// Get 从缓存中获取编译计划。若缓存未启用或未命中，返回 (nil, false)。
func (p *PlanCache) Get(hash uint64) (*query.Matcher, error, bool) {
	if p.capacity == 0 {
		return nil, nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if elem, ok := p.cache[hash]; ok {
		// 移到队首（最近使用）。
		p.lru.MoveToFront(elem)
		p.hits++
		entry := elem.Value.(*planCacheEntry)
		return entry.matcher, entry.err, true
	}
	p.misses++
	return nil, nil, false
}

// Set 将编译计划存入缓存。缓存满时淘汰最久未用的条目。
func (p *PlanCache) Set(hash uint64, matcher *query.Matcher, err error) {
	if p.capacity == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// 已存在时更新值并移到队首。
	if elem, ok := p.cache[hash]; ok {
		elem.Value = &planCacheEntry{matcher: matcher, err: err}
		p.lru.MoveToFront(elem)
		return
	}
	// 淘汰：超过容量时移除队尾（最久未用）。
	for p.lru.Len() >= p.capacity {
		tail := p.lru.Back()
		if tail == nil {
			break
		}
		p.lru.Remove(tail)
		// 需要从 cache map 中删除。由于不知道 key，遍历删除（容量小，可接受）。
		for k, v := range p.cache {
			if v == tail {
				delete(p.cache, k)
				break
			}
		}
	}
	elem := p.lru.PushFront(&planCacheEntry{matcher: matcher, err: err})
	p.cache[hash] = elem
}

// Stats 返回缓存命中/未命中统计。
func (p *PlanCache) Stats() (hits, misses int64, size int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits, p.misses, p.lru.Len()
}

// ---- 集成到引擎 ----

// 在 Engine 中增加 planCache 字段，并在 New 中初始化。
// compileFilter 检查缓存：命中直接返回，未命中编译后存入。

// compileFilterWithCache 是 compileFilter 的缓存版本。
// 若引擎配置了 planCache 且 filter 命中缓存，直接返回编译结果。
func (e *Engine) compileFilterWithCache(filter bson.M) (*query.Matcher, error) {
	if e.planCache == nil {
		// 未启用缓存，走原路径。
		return compileFilter(filter)
	}
	hash := filterHash(filter)
	if m, err, ok := e.planCache.Get(hash); ok {
		return m, err
	}
	m, err := compileFilter(filter)
	e.planCache.Set(hash, m, err)
	return m, err
}
