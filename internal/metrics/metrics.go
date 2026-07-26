// Package metrics 提供轻量的运行时性能监控指标。
//
// 采用原子操作实现无锁计数，适合高并发场景下的性能统计，
// 覆盖 CRUD 操作计数、错误计数与累计耗时，可周期性快照上报。
package metrics

import (
	"sync/atomic"
	"time"
)

// Metrics 聚合了系统的核心运行指标。所有字段均以原子方式读写，保证并发安全。
type Metrics struct {
	insertCount atomic.Int64 // 累计插入操作数
	findCount   atomic.Int64 // 累计查询操作数
	updateCount atomic.Int64 // 累计更新操作数
	deleteCount atomic.Int64 // 累计删除操作数
	errorCount  atomic.Int64 // 累计错误数
	totalNanos  atomic.Int64 // 所有操作累计耗时（纳秒）
	opCount     atomic.Int64 // 参与耗时统计的操作总数
}

// New 创建一个全新的指标收集器。
func New() *Metrics {
	return &Metrics{}
}

// OpType 表示被统计的操作类型。
type OpType int

const (
	// OpInsert 表示插入操作。
	OpInsert OpType = iota
	// OpFind 表示查询操作。
	OpFind
	// OpUpdate 表示更新操作。
	OpUpdate
	// OpDelete 表示删除操作。
	OpDelete
)

// IncOp 累加指定类型操作的计数。使用原子操作，无需加锁。
func (m *Metrics) IncOp(op OpType) {
	switch op {
	case OpInsert:
		m.insertCount.Add(1)
	case OpFind:
		m.findCount.Add(1)
	case OpUpdate:
		m.updateCount.Add(1)
	case OpDelete:
		m.deleteCount.Add(1)
	}
}

// IncError 累加错误计数。
func (m *Metrics) IncError() {
	m.errorCount.Add(1)
}

// Observe 记录一次操作的耗时，用于计算平均延迟。
func (m *Metrics) Observe(d time.Duration) {
	m.totalNanos.Add(int64(d))
	m.opCount.Add(1)
}

// Snapshot 是某一时刻指标的只读快照。
type Snapshot struct {
	InsertCount int64         // 累计插入数
	FindCount   int64         // 累计查询数
	UpdateCount int64         // 累计更新数
	DeleteCount int64         // 累计删除数
	ErrorCount  int64         // 累计错误数
	AvgLatency  time.Duration // 平均操作延迟
}

// Snapshot 生成当前指标的快照，供日志或监控端点读取。
func (m *Metrics) Snapshot() Snapshot {
	opCount := m.opCount.Load()
	var avg time.Duration
	if opCount > 0 {
		avg = time.Duration(m.totalNanos.Load() / opCount)
	}
	return Snapshot{
		InsertCount: m.insertCount.Load(),
		FindCount:   m.findCount.Load(),
		UpdateCount: m.updateCount.Load(),
		DeleteCount: m.deleteCount.Load(),
		ErrorCount:  m.errorCount.Load(),
		AvgLatency:  avg,
	}
}
