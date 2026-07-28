// Package metrics 提供轻量的运行时性能监控指标。
//
// 采用原子操作实现无锁计数，适合高并发场景下的性能统计，
// 覆盖 CRUD 操作计数、错误计数、累计耗时与延迟分布（含 P99 分位数），
// 可周期性快照上报。
package metrics

import (
	"sync/atomic"
	"time"
)

// 预定义延迟分桶边界（毫秒），用于构建 P99 近似直方图。
// 这些桶覆盖从 1µs 到 10s 的范围，满足 APM 监控的典型需求。
var defaultBuckets = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10, 50, 100, 500, 1000, 5000, 10000}

// Metrics 聚合了系统的核心运行指标。所有字段均以原子方式读写，保证并发安全。
// 延迟分布使用 Prometheus 风格的累积直方图，支持 P50/P90/P99 分位数估算。
type Metrics struct {
	insertCount atomic.Int64 // 累计插入操作数
	findCount   atomic.Int64 // 累计查询操作数
	updateCount atomic.Int64 // 累计更新操作数
	deleteCount atomic.Int64 // 累计删除操作数
	errorCount  atomic.Int64 // 累计错误数
	totalNanos  atomic.Int64 // 所有操作累计耗时（纳秒）
	opCount     atomic.Int64 // 参与耗时统计的操作总数

	// 延迟直方图（累积桶），用于 P99 分位数计算。
	// buckets[i] 存储耗时 <= bucketBounds[i] 毫秒的操作数。
	bucketBounds []float64
	buckets      []atomic.Int64
}

// New 创建一个全新的指标收集器。
func New() *Metrics {
	m := &Metrics{
		bucketBounds: defaultBuckets,
		buckets:      make([]atomic.Int64, len(defaultBuckets)),
	}
	return m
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

// Observe 记录一次操作的耗时，用于计算平均延迟与 P99 分位数。
func (m *Metrics) Observe(d time.Duration) {
	m.totalNanos.Add(int64(d))
	m.opCount.Add(1)

	// 将耗时映射到直方图桶（毫秒精度）。
	ms := float64(d) / float64(time.Millisecond)
	for i, bound := range m.bucketBounds {
		if ms <= bound {
			m.buckets[i].Add(1)
		}
	}
}

// Snapshot 是某一时刻指标的只读快照。
type Snapshot struct {
	InsertCount int64         // 累计插入数
	FindCount   int64         // 累计查询数
	UpdateCount int64         // 累计更新数
	DeleteCount int64         // 累计删除数
	ErrorCount  int64         // 累计错误数
	AvgLatency  time.Duration // 平均操作延迟
	P50Latency  time.Duration // P50 中位数延迟
	P90Latency  time.Duration // P90 延迟
	P99Latency  time.Duration // P99 延迟（99% 请求在此延迟以内）
	TotalOps    int64         // 总操作数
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
		P50Latency:  m.percentile(50),
		P90Latency:  m.percentile(90),
		P99Latency:  m.percentile(99),
		TotalOps:    opCount,
	}
}

// percentile 根据累积直方图估算第 p 分位数（毫秒）。
//
// buckets[i] 是耗时 <= bucketBounds[i] 的累积计数（Prometheus 风格），
// 因此只需找到首个累积计数 >= 目标位次的桶，再在桶内线性插值即可。
func (m *Metrics) percentile(p int) time.Duration {
	opCount := m.opCount.Load()
	if opCount == 0 {
		return 0
	}
	target := float64(opCount) * float64(p) / 100.0

	prevBound := 0.0
	var prevCum int64
	for i, bound := range m.bucketBounds {
		cum := m.buckets[i].Load()
		if float64(cum) >= target {
			// 命中该桶：在 (prevBound, bound] 区间内按均匀分布线性插值。
			inBucket := cum - prevCum
			if inBucket == 0 {
				return time.Duration(bound * float64(time.Millisecond))
			}
			fraction := (target - float64(prevCum)) / float64(inBucket)
			estimated := prevBound + (bound-prevBound)*fraction
			return time.Duration(estimated * float64(time.Millisecond))
		}
		prevBound = bound
		prevCum = cum
	}
	// 超出最大桶边界，使用最大边界值。
	return time.Duration(m.bucketBounds[len(m.bucketBounds)-1] * float64(time.Millisecond))
}
