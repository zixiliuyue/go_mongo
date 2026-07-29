// Package engine 的主从复制（replication）实现。
//
// 背景与动机：
//
//	单机部署无高可用与读扩展。本文件基于内存 oplog（见 oplog.go）实现最小可用的
//	异步主从复制：主节点（primary）把写事件记录到 oplog；从节点（secondary）持有
//	自己的引擎，周期性从主节点按 opTime 增量拉取 oplog 事件并重放到本地存储，
//	从而“最终一致”地追随主节点。
//
// 组件：
//   - ReplicationSource：复制事件来源抽象（主节点引擎天然实现它）；
//   - ApplyOplogEntry：把单条 oplog 事件重放到某个引擎（幂等，供从节点使用）；
//   - Replicator：从节点侧的拉取-重放循环，可单步（SyncOnce）或后台运行（Start）。
//
// 设计取舍（保持最小可用实现）：
//   - 异步复制：从节点存在有界延迟，不做同步复制/多数派确认；
//   - 从主节点内存 oplog 拉取，故仅能复制“仍保留在 oplog 环形缓冲内”的事件；
//     从节点需以不低于 oplog 容量/写入速率的频率追随，否则可能落后于最旧保留事件；
//   - 重放为幂等的“按主键 upsert / 删除”，从节点重复应用同一事件安全；
//   - 未实现选主与故障切换（仅主从异步复制这一层）。
package engine

import (
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// ReplicationSource 抽象复制事件来源：按 opTime 增量拉取变更事件。
// 主节点的 *Engine 通过 OplogSince 天然实现该接口。
type ReplicationSource interface {
	// OplogSince 返回 opTime 严格大于 after 的全部变更事件（按 opTime 升序）。
	OplogSince(after int64) []OplogEntry
}

// ApplyOplogEntry 将单条 oplog 事件重放到本引擎（供从节点使用）。
//
// 重放规则（幂等）：
//   - insert / update：按事件中的完整文档整体写入（存在即覆盖，不存在即新增）；
//   - delete：按文档主键删除（不存在则无操作）。
//
// 重放走底层存储 + 二级索引维护，但不再记录到本节点 oplog（避免级联/回环）。
func (e *Engine) ApplyOplogEntry(entry OplogEntry) error {
	coll := e.Collection(entry.Namespace)
	switch entry.Op {
	case opInsert, opUpdate:
		return coll.replicaUpsert(entry.Doc)
	case opDelete:
		return coll.replicaDelete(entry.DocKey)
	default:
		return nil
	}
}

// replicaUpsert 按文档 _id 整体写入（存在即覆盖），并维护二级索引。
// 不记录 oplog（从节点重放路径）。调用方保证 doc 含 _id。
func (c *Collection) replicaUpsert(doc bson.M) error {
	if doc == nil {
		return nil
	}
	id := ensureID(doc)
	idb, err := idBytes(id)
	if err != nil {
		return err
	}
	key := c.docKey(idb)

	// 读取旧文档（若存在）以正确维护二级索引。
	var oldDoc bson.M
	if raw, gerr := c.engine.store.Get(key); gerr == nil {
		var d bson.M
		if bson.Unmarshal(raw, &d) == nil {
			oldDoc = d
		}
	}

	raw, err := bson.Marshal(doc)
	if err != nil {
		return err
	}
	if err := c.engine.store.Put(key, raw); err != nil {
		return err
	}
	if oldDoc != nil {
		c.engine.indexes.onUpdate(c.namespace, oldDoc, doc, string(key))
	} else {
		c.engine.indexes.onInsert(c.namespace, doc, string(key))
	}
	return nil
}

// replicaDelete 按主键删除文档并维护二级索引。不记录 oplog（从节点重放路径）。
func (c *Collection) replicaDelete(docKey bson.M) error {
	id, ok := docKey["_id"]
	if !ok {
		return nil
	}
	idb, err := idBytes(id)
	if err != nil {
		return err
	}
	key := c.docKey(idb)

	// 读取旧文档以维护二级索引；不存在则视为已删除（幂等）。
	raw, gerr := c.engine.store.Get(key)
	if gerr != nil {
		return nil
	}
	var oldDoc bson.M
	_ = bson.Unmarshal(raw, &oldDoc)
	if err := c.engine.store.Delete(key); err != nil {
		return err
	}
	if oldDoc != nil {
		c.engine.indexes.onDelete(c.namespace, oldDoc, string(key))
	}
	return nil
}

// Replicator 是从节点侧的复制器：从来源拉取 oplog 事件并重放到本地引擎。
type Replicator struct {
	source ReplicationSource // 复制事件来源（主节点）
	target *Engine           // 本地（从节点）引擎

	mu       sync.Mutex
	lastTime int64         // 已重放到的最大 opTime（续拉起点）
	stop     chan struct{} // 后台循环停止信号
	running  bool
}

// NewReplicator 创建从节点复制器，从来源的 opTime>startAfter 开始追随。
func NewReplicator(source ReplicationSource, target *Engine, startAfter int64) *Replicator {
	return &Replicator{source: source, target: target, lastTime: startAfter}
}

// LastAppliedOpTime 返回已重放到的最大 opTime。
func (r *Replicator) LastAppliedOpTime() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastTime
}

// SyncOnce 执行一次增量拉取并重放，返回本次重放的事件数。
// 幂等且线程安全：可反复调用以追随主节点。
func (r *Replicator) SyncOnce() (int, error) {
	r.mu.Lock()
	after := r.lastTime
	r.mu.Unlock()

	entries := r.source.OplogSince(after)
	applied := 0
	for _, en := range entries {
		if err := r.target.ApplyOplogEntry(en); err != nil {
			return applied, err
		}
		applied++
		r.mu.Lock()
		if en.OpTime > r.lastTime {
			r.lastTime = en.OpTime
		}
		r.mu.Unlock()
	}
	return applied, nil
}

// Start 启动后台复制循环，每 interval 拉取重放一次，直到 Stop 被调用。
// interval<=0 时使用默认 1 秒。onError 可为 nil（默认忽略重放错误，等待下轮重试）。
func (r *Replicator) Start(interval time.Duration, onError func(error)) {
	if interval <= 0 {
		interval = time.Second
	}
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return
	}
	r.running = true
	r.stop = make(chan struct{})
	stop := r.stop
	r.mu.Unlock()

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if _, err := r.SyncOnce(); err != nil && onError != nil {
					onError(err)
				}
			}
		}
	}()
}

// Stop 停止后台复制循环（幂等）。
func (r *Replicator) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.running {
		return
	}
	r.running = false
	close(r.stop)
}
