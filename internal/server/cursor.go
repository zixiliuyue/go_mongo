// Package server 的游标（cursor）管理与分页支持。
//
// MongoDB 的 find 命令在结果集较大时不会一次性返回全部文档，而是返回首批
// （firstBatch）以及一个非零的 cursor.id；客户端随后通过 getMore 命令携带该
// id 分批拉取剩余结果，最终通过 killCursors 或结果耗尽来释放游标。
//
// 本实现将一次查询的全量结果快照缓存在服务端游标中，按 batchSize 分批下发。
// 采用快照语义（查询时一次性取全量结果），实现简单且批次间结果稳定；代价是
// 大结果集会占用与结果规模成正比的内存，适合中小规模数据集。游标带最大空闲
// 过期时间，避免客户端异常退出导致游标泄漏。
package server

import (
	"sync"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// defaultBatchSize 是未显式指定 batchSize 时的默认单批文档数，与 MongoDB 一致。
const defaultBatchSize = 101

// cursorIdleTTL 是游标的最大空闲存活时间，超过则被后台清理回收。
const cursorIdleTTL = 10 * time.Minute

// cursor 表示一个服务端游标，缓存查询结果快照并记录下发进度。
type cursor struct {
	id         int64     // 游标唯一 id（全局自增，非 0）
	ns         string    // 命名空间 "db.coll"，getMore 校验用
	docs       []bson.M  // 结果快照（含首批已下发部分）
	pos        int       // 下一批的起始下标
	lastaccess time.Time // 最近一次访问时间，用于空闲过期回收

	// ---- 变更流（change stream）长驻游标字段 ----
	watch     bool             // 是否为变更流长驻游标
	watchNS   string           // 变更流命名空间过滤（""/"db."/"db.coll"）
	lastToken int64            // 上次已下发事件的 resumeToken（opTime）
	engine    *changeStreamSrc // 变更事件来源
}

// changeStreamSrc 抽象变更流游标所需的事件拉取能力，便于解耦与测试。
type changeStreamSrc struct {
	watch func(nsFilter string, after int64) []bson.M
}

// cursorManager 管理服务端所有活跃游标，并发安全。
type cursorManager struct {
	mu      sync.Mutex
	nextID  int64 // 游标 id 自增源（通过 atomic 递增）
	cursors map[int64]*cursor
}

// newCursorManager 创建游标管理器。
func newCursorManager() *cursorManager {
	return &cursorManager{cursors: make(map[int64]*cursor)}
}

// register 为一批剩余结果创建游标并返回其 id。remaining 为已切掉首批后的剩余文档。
func (m *cursorManager) register(ns string, remaining []bson.M) int64 {
	id := atomic.AddInt64(&m.nextID, 1)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cursors[id] = &cursor{
		id:         id,
		ns:         ns,
		docs:       remaining,
		pos:        0,
		lastaccess: time.Now(),
	}
	return id
}

// nextBatch 从指定游标取下一批文档，返回批次、游标是否耗尽、游标是否存在。
//   - 若取完后无剩余，返回 exhausted=true，并自动删除该游标；
//   - 若 id 不存在（已耗尽/被杀/过期），返回 ok=false。
func (m *cursorManager) nextBatch(id int64, batchSize int) (batch []bson.M, exhausted, ok bool) {
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	c, exists := m.cursors[id]
	if !exists {
		return nil, false, false
	}

	end := c.pos + batchSize
	if end > len(c.docs) {
		end = len(c.docs)
	}
	batch = c.docs[c.pos:end]
	c.pos = end
	c.lastaccess = time.Now()

	// 已下发完毕：删除游标并标记耗尽。
	if c.pos >= len(c.docs) {
		delete(m.cursors, id)
		exhausted = true
	}
	return batch, exhausted, true
}

// registerWatch 为变更流创建一个长驻游标，从 startToken（opTime）之后开始订阅。
// src 提供按命名空间过滤、按 token 增量拉取的能力。
func (m *cursorManager) registerWatch(ns, watchNS string, startToken int64, src *changeStreamSrc) int64 {
	id := atomic.AddInt64(&m.nextID, 1)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cursors[id] = &cursor{
		id:         id,
		ns:         ns,
		watch:      true,
		watchNS:    watchNS,
		lastToken:  startToken,
		engine:     src,
		lastaccess: time.Now(),
	}
	return id
}

// nextWatchBatch 从变更流长驻游标拉取自上次以来的新事件。
// 变更流游标永不“耗尽”（exhausted 恒为 false，cursor.id 保持非零），
// 无新事件时返回空批次；不存在的游标返回 ok=false。
func (m *cursorManager) nextWatchBatch(id int64, batchSize int) (batch []bson.M, ok bool) {
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	c, exists := m.cursors[id]
	if !exists || !c.watch {
		return nil, false
	}
	events := c.engine.watch(c.watchNS, c.lastToken)
	if len(events) > batchSize {
		events = events[:batchSize]
	}
	// 推进 lastToken 到本批最后一个事件的 resumeToken。
	for _, ev := range events {
		if tok, ok := resumeTokenOf(ev); ok {
			c.lastToken = tok
		}
	}
	c.lastaccess = time.Now()
	return events, true
}

// resumeTokenOf 从变更事件文档中提取 resumeToken（_id._data 中的 opTime）。
func resumeTokenOf(ev bson.M) (int64, bool) {
	idm, ok := ev["_id"].(bson.M)
	if !ok {
		return 0, false
	}
	switch v := idm["_data"].(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	default:
		return 0, false
	}
}

// kill 删除指定 id 的游标，返回是否确有该游标被删除。
func (m *cursorManager) kill(id int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.cursors[id]; ok {
		delete(m.cursors, id)
		return true
	}
	return false
}

// reapExpired 回收空闲超过 TTL 的游标，返回回收数量。供后台定期调用。
func (m *cursorManager) reapExpired(now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id, c := range m.cursors {
		if now.Sub(c.lastaccessSafe()) > cursorIdleTTL {
			delete(m.cursors, id)
			n++
		}
	}
	return n
}

// lastaccessSafe 返回游标最近访问时间（封装以便未来扩展并发保护）。
func (c *cursor) lastaccessSafe() time.Time {
	return c.lastaccess
}

// count 返回当前活跃游标数量，供监控与测试使用。
func (m *cursorManager) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.cursors)
}
