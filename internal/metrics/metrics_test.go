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
	if m.Snapshot().AvgLatency != 0 {
		t.Error("无操作时平均延迟应为 0")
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
