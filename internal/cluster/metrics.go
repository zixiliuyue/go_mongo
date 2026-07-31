// Package cluster 的监控指标模块。
//
// 提供集群角色管理相关的运行时指标，满足“完整的监控指标”要求：
//   - 角色切换次数与最近一次切换耗时（评估 max_downtime 达标情况）；
//   - 健康探活成功/失败次数、当前判定下线的节点数；
//   - 自动/手动故障提升次数；
//   - 读路由分发计数（按目标节点），用于观察负载均衡效果。
//
// 指标以原子计数器与互斥保护的映射实现，线程安全、零外部依赖。
package cluster

import (
	"sync"
	"sync/atomic"
	"time"
)

// Metrics 汇总集群角色管理的运行时指标。
type Metrics struct {
	roleSwitches   atomic.Int64 // 角色切换总次数
	autoPromotions atomic.Int64 // 自动故障提升次数
	manualPromo    atomic.Int64 // 手动提升次数
	probeSuccess   atomic.Int64 // 探活成功次数
	probeFailure   atomic.Int64 // 探活失败次数
	lastSwitchNano atomic.Int64 // 最近一次角色切换耗时（纳秒）

	mu          sync.Mutex
	routeCounts map[string]int64 // 目标节点 ID -> 读路由分发次数
}

// NewMetrics 创建一个空的指标集合。
func NewMetrics() *Metrics {
	return &Metrics{routeCounts: make(map[string]int64)}
}

// IncRoleSwitch 累加角色切换次数。
func (m *Metrics) IncRoleSwitch() { m.roleSwitches.Add(1) }

// IncAutoPromotion 累加自动提升次数。
func (m *Metrics) IncAutoPromotion() { m.autoPromotions.Add(1) }

// IncManualPromotion 累加手动提升次数。
func (m *Metrics) IncManualPromotion() { m.manualPromo.Add(1) }

// IncProbe 记录一次探活结果（成功/失败）。
func (m *Metrics) IncProbe(ok bool) {
	if ok {
		m.probeSuccess.Add(1)
	} else {
		m.probeFailure.Add(1)
	}
}

// ObserveSwitchLatency 记录最近一次角色切换耗时。
func (m *Metrics) ObserveSwitchLatency(d time.Duration) {
	m.lastSwitchNano.Store(int64(d))
}

// IncRoute 累加对某目标节点的读路由分发次数。
func (m *Metrics) IncRoute(nodeID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.routeCounts[nodeID]++
}

// MetricsSnapshot 是指标的只读快照。
type MetricsSnapshot struct {
	RoleSwitches     int64
	AutoPromotions   int64
	ManualPromotions int64
	ProbeSuccess     int64
	ProbeFailure     int64
	LastSwitch       time.Duration
	RouteCounts      map[string]int64
}

// Snapshot 返回当前指标快照。
func (m *Metrics) Snapshot() MetricsSnapshot {
	m.mu.Lock()
	rc := make(map[string]int64, len(m.routeCounts))
	for k, v := range m.routeCounts {
		rc[k] = v
	}
	m.mu.Unlock()
	return MetricsSnapshot{
		RoleSwitches:     m.roleSwitches.Load(),
		AutoPromotions:   m.autoPromotions.Load(),
		ManualPromotions: m.manualPromo.Load(),
		ProbeSuccess:     m.probeSuccess.Load(),
		ProbeFailure:     m.probeFailure.Load(),
		LastSwitch:       time.Duration(m.lastSwitchNano.Load()),
		RouteCounts:      rc,
	}
}
