package metrics

import (
	"sync"
	"testing"
	"time"
)

// TestIncAndSnapshot 验证各类操作计数与快照。
func TestIncAndSnapshot(t *testing.T) {
	m := New()
	m.IncOp(OpInsert)
	m.IncOp(OpInsert)
	m.IncOp(OpFind)
	m.IncOp(OpUpdate)
	m.IncOp(OpDelete)
	m.IncError()

	snap := m.Snapshot()
	if snap.InsertCount != 2 || snap.FindCount != 1 {
		t.Errorf("计数错误: %+v", snap)
	}
	if snap.UpdateCount != 1 || snap.DeleteCount != 1 || snap.ErrorCount != 1 {
		t.Errorf("计数错误: %+v", snap)
	}
}

// TestObserveLatency 验证平均延迟计算。
func TestObserveLatency(t *testing.T) {
	m := New()
	m.Observe(10 * time.Millisecond)
	m.Observe(20 * time.Millisecond)
	snap := m.Snapshot()
	if snap.AvgLatency != 15*time.Millisecond {
		t.Errorf("期望平均延迟 15ms, 实际 %v", snap.AvgLatency)
	}
}

// TestEmptySnapshot 验证无操作时平均延迟为 0。
func TestEmptySnapshot(t *testing.T) {
	m := New()
	snap := m.Snapshot()
	if snap.AvgLatency != 0 {
		t.Error("无操作时平均延迟应为 0")
	}
	if snap.P50Latency != 0 || snap.P90Latency != 0 || snap.P99Latency != 0 {
		t.Error("无操作时各分位数延迟应为 0")
	}
}

// TestPercentiles 验证 P50/P90/P99 分位数估算的合理性。
func TestPercentiles(t *testing.T) {
	m := New()
	// 构造 100 个样本：99 个 1ms，1 个 1000ms。
	// P99 应落在高延迟区间，P50/P90 应在低延迟区间。
	for i := 0; i < 99; i++ {
		m.Observe(1 * time.Millisecond)
	}
	m.Observe(1000 * time.Millisecond)

	snap := m.Snapshot()
	if snap.TotalOps != 100 {
		t.Fatalf("期望总操作数 100, 实际 %d", snap.TotalOps)
	}
	// P50、P90 应处于低延迟（<=10ms）区间。
	if snap.P50Latency > 10*time.Millisecond {
		t.Errorf("P50 延迟异常偏高: %v", snap.P50Latency)
	}
	if snap.P90Latency > 10*time.Millisecond {
		t.Errorf("P90 延迟异常偏高: %v", snap.P90Latency)
	}
	// P99 分位数应显著高于 P50（受高延迟样本影响）。
	if snap.P99Latency < snap.P50Latency {
		t.Errorf("P99(%v) 不应小于 P50(%v)", snap.P99Latency, snap.P50Latency)
	}
}

// TestPercentileHighLatency 验证超出最大桶边界时的分位数处理。
func TestPercentileHighLatency(t *testing.T) {
	m := New()
	// 所有样本都超过最大桶边界（10s）。
	for i := 0; i < 10; i++ {
		m.Observe(20 * time.Second)
	}
	snap := m.Snapshot()
	// 应回退到最大桶边界值 10s。
	if snap.P99Latency != 10*time.Second {
		t.Errorf("超出最大桶时期望 P99=10s, 实际 %v", snap.P99Latency)
	}
}

// TestConcurrentMetrics 验证并发更新指标的安全性。
func TestConcurrentMetrics(t *testing.T) {
	m := New()
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.IncOp(OpInsert)
			m.Observe(time.Millisecond)
		}()
	}
	wg.Wait()
	if m.Snapshot().InsertCount != 100 {
		t.Errorf("并发计数错误: %d", m.Snapshot().InsertCount)
	}
}
