// Package engine 的操作日志（oplog）实现。
//
// 背景与动机：
//
//	变更流（Change Streams，建议3）与主从复制（建议7）都需要一个“按时间顺序记录
//	所有写操作”的事件源。本文件在引擎层维护一个内存中的环形 oplog：每次 insert /
//	update / delete 成功后追加一条变更事件，供订阅者（变更流长驻游标、复制从节点）
//	按序拉取。
//
// 设计取舍（保持最小可用实现）：
//   - oplog 为内存环形缓冲，容量上限固定（超过后丢弃最旧事件），避免无界增长；
//     这足以支撑“近实时订阅”与“从节点低延迟追随”，不追求持久化 oplog 与全量回溯；
//   - 每条事件带单调递增的 opTime（时间戳序号），订阅者以“上次已读 opTime”增量拉取；
//   - 事件为写操作成功后的“已提交视图”，与二级索引维护在同一路径上记录，顺序一致。
//
// 并发安全：oplog 内部使用互斥锁保护，写入与读取均加锁。
package engine

import (
	"sync"

	"go.mongodb.org/mongo-driver/bson"
)

// oplogOpType 表示变更事件的操作类型。
type oplogOpType string

const (
	opInsert oplogOpType = "insert" // 插入
	opUpdate oplogOpType = "update" // 更新（含替换）
	opDelete oplogOpType = "delete" // 删除
)

// defaultOplogCapacity 是内存 oplog 的默认容量（保留最近 N 条事件）。
const defaultOplogCapacity = 4096

// OplogEntry 是一条变更事件，供变更流与复制消费。
type OplogEntry struct {
	OpTime    int64       // 单调递增的操作序号，订阅者据此增量拉取
	Op        oplogOpType // 操作类型：insert/update/delete
	Namespace string      // 命名空间 "db.coll"
	DocKey    bson.M      // 文档主键 {_id: ...}，用于定位变更文档
	Doc       bson.M      // insert/update 的完整新文档；delete 时为被删文档（可能仅含 _id）
}

// oplogPersister 抽象 oplog 的磁盘持久化后端，便于在不同存储格式实现间切换
// （例如基础的 v1 追加日志与带文件头/索引/双 CRC 的 v2 格式），并方便测试替换。
//
// 约定：
//   - appendEntry 持久化单条事件（按 opTime 递增顺序调用）；
//   - readSince 返回 opTime 严格大于 after 的事件（用于断点续读）；
//   - sync 将已写入内容刷到磁盘（fsync）；close 释放底层资源。
type oplogPersister interface {
	appendEntry(entry OplogEntry) error
	readSince(after int64) ([]OplogEntry, error)
	sync() error
	close() error
}

// oplog 是操作日志：内存环形缓冲用于近实时订阅；可选挂接持久化后端（store），
// 使事件落盘、进程重启后可续读、崩溃后不丢已确认变更。
type oplog struct {
	mu       sync.Mutex
	entries  []OplogEntry // 内存环形缓冲（按 opTime 升序存放最近 capacity 条）
	capacity int          // 内存容量上限
	nextTime int64        // 下一条事件的 opTime（自增源）

	store  oplogPersister // 持久化后端；nil 表示纯内存模式
	logger Logger         // 用于记录落盘失败等错误；nil 时不记录
}

// newOplog 创建一个指定容量的纯内存 oplog；capacity<=0 时使用默认容量。
func newOplog(capacity int) *oplog {
	if capacity <= 0 {
		capacity = defaultOplogCapacity
	}
	return &oplog{capacity: capacity, nextTime: 1}
}

// append 追加一条变更事件并分配 opTime。启用持久化时先落盘再入内存环形缓冲；
// 内存超过容量时丢弃最旧事件（磁盘保留全量，不受内存容量限制）。
func (o *oplog) append(op oplogOpType, ns string, doc bson.M) OplogEntry {
	o.mu.Lock()
	defer o.mu.Unlock()

	entry := OplogEntry{
		OpTime:    o.nextTime,
		Op:        op,
		Namespace: ns,
		DocKey:    docKeyOf(doc),
		Doc:       doc,
	}
	o.nextTime++
	// 先持久化（若启用）：保证“已确认即不丢”，落盘失败不阻断内存记录（尽力而为），
	// 但需记录日志/告警，避免复制/变更流出现难以排查的静默断点。
	if o.store != nil {
		if err := o.store.appendEntry(entry); err != nil && o.logger != nil {
			o.logger.Error("oplog 事件落盘失败", "ns", ns, "opTime", entry.OpTime, "err", err.Error())
		}
	}
	o.entries = append(o.entries, entry)
	// 内存环形裁剪：超过容量时丢弃最旧事件。
	if len(o.entries) > o.capacity {
		o.entries = o.entries[len(o.entries)-o.capacity:]
	}
	return entry
}

// since 返回 opTime 严格大于 after 的全部事件（按 opTime 升序）。
// 订阅者以“上次已读 opTime”作为 after 增量拉取；传入 0 表示从最早保留的事件开始。
//
// 混合查询：当请求的起点早于内存窗口（after+1 < 内存中最旧事件的 opTime）且启用了
// 持久化时，从磁盘读取所需区间，实现超出内存环形容量的“断点续读”。
func (o *oplog) since(after int64) []OplogEntry {
	o.mu.Lock()
	defer o.mu.Unlock()

	// 内存窗口能覆盖请求起点时，直接从内存返回（快路径）。
	if o.memoryCovers(after) {
		return o.memorySince(after)
	}
	// 否则若有持久化后端，从磁盘读取（慢路径，支持超出内存容量的续读）。
	if o.store != nil {
		if entries, err := o.store.readSince(after); err == nil {
			return entries
		}
	}
	// 无持久化或读盘失败：退回内存尽力返回。
	return o.memorySince(after)
}

// memoryCovers 判断内存环形缓冲是否覆盖请求起点：
// 内存为空视为不覆盖；否则要求下一条待读事件（after+1）不早于内存中最旧事件。
func (o *oplog) memoryCovers(after int64) bool {
	if len(o.entries) == 0 {
		return false
	}
	oldest := o.entries[0].OpTime
	return after+1 >= oldest
}

// memorySince 从内存环形缓冲返回 opTime>after 的事件。调用方需持有 o.mu。
func (o *oplog) memorySince(after int64) []OplogEntry {
	var out []OplogEntry
	for _, e := range o.entries {
		if e.OpTime > after {
			out = append(out, e)
		}
	}
	return out
}

// lastOpTime 返回当前最新事件的 opTime；无事件时返回 0。
func (o *oplog) lastOpTime() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.entries) == 0 {
		return 0
	}
	return o.entries[len(o.entries)-1].OpTime
}

// close 关闭持久化后端（若有）。纯内存模式为无操作。
func (o *oplog) close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.store != nil {
		return o.store.close()
	}
	return nil
}

// docKeyOf 从文档中提取主键 {_id: ...}；无 _id 时返回空文档。
func docKeyOf(doc bson.M) bson.M {
	if doc == nil {
		return bson.M{}
	}
	if id, ok := doc["_id"]; ok {
		return bson.M{"_id": id}
	}
	return bson.M{}
}

// recordOplog 在引擎层记录一条变更事件。oplog 未启用（nil）时静默跳过。
// doc 会被浅拷贝语义地存入事件（调用方保证不再修改传入文档）。
func (e *Engine) recordOplog(op oplogOpType, ns string, doc bson.M) {
	if e.oplog == nil {
		return
	}
	e.oplog.append(op, ns, doc)
}

// OplogSince 返回 opTime 大于 after 的变更事件（供变更流/复制消费）。
// oplog 未启用时返回 nil。
func (e *Engine) OplogSince(after int64) []OplogEntry {
	if e.oplog == nil {
		return nil
	}
	return e.oplog.since(after)
}

// OplogLastOpTime 返回最新事件的 opTime；oplog 未启用或无事件时返回 0。
func (e *Engine) OplogLastOpTime() int64 {
	if e.oplog == nil {
		return 0
	}
	return e.oplog.lastOpTime()
}

// EnableOplog 启用引擎的内存 oplog（幂等）。capacity<=0 时使用默认容量。
// 变更流与复制功能依赖 oplog；未启用时相关订阅将得到空结果。
func (e *Engine) EnableOplog(capacity int) {
	if e.oplog == nil {
		e.oplog = newOplog(capacity)
	}
}

// EnableOplogPersistent 启用带磁盘持久化的 oplog（幂等），使用 v2 存储格式。
//
// v2 格式提供文件头、自描述记录（双 CRC + 记录魔数）、稀疏索引与可配置 fsync 策略：
// 事件追加写入 dir/oplog.v2.log；进程重启时校验并重放该文件重建内存环形缓冲、
// 稀疏索引与 nextTime，从而支持变更流/复制的断点续读与崩溃恢复。capacity<=0 时
// 使用默认内存容量（磁盘保留全量，不受此容量限制）。
//
// 默认采用后台定时刷盘（syncInterval），在吞吐与可靠性间取得平衡。
func (e *Engine) EnableOplogPersistent(dir string, capacity int) error {
	return e.enableOplogPersistentV2(dir, capacity, defaultOplogV2Options())
}

// enableOplogPersistentV2 是 v2 持久化的内部实现，接受可配置的 v2 选项。
func (e *Engine) enableOplogPersistentV2(dir string, capacity int, opts oplogV2Options) error {
	if capacity <= 0 {
		capacity = defaultOplogCapacity
	}
	if e.oplog == nil {
		e.oplog = newOplog(capacity)
	}
	store, entries, err := openOplogStoreV2(dir, capacity, opts)
	if err != nil {
		return err
	}
	e.oplog.mu.Lock()
	defer e.oplog.mu.Unlock()
	e.oplog.store = store
	// 应用内存容量（覆盖 New 时的默认容量），并按容量裁剪重放结果。
	e.oplog.capacity = capacity
	if len(entries) > 0 {
		e.oplog.entries = entries
		e.oplog.nextTime = entries[len(entries)-1].OpTime + 1
	}
	return nil
}

// CloseOplog 关闭 oplog 的持久化后端（若有），用于优雅关闭时释放文件句柄。
func (e *Engine) CloseOplog() error {
	if e.oplog == nil {
		return nil
	}
	return e.oplog.close()
}
