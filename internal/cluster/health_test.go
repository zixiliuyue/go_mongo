// Package cluster 的健康检查单元测试。
package cluster

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// scriptedPinger 是可编程探活桩：按节点 ID 返回预设结果。
type scriptedPinger struct {
	mu   sync.Mutex
	fail map[string]bool // 对哪些节点返回失败
}

func newScriptedPinger() *scriptedPinger {
	return &scriptedPinger{fail: make(map[string]bool)}
}

func (p *scriptedPinger) setFail(id string, f bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fail[id] = f
}

func (p *scriptedPinger) Ping(node NodeState) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail[node.ID] {
		return errors.New("探活失败")
	}
	return nil
}

// TestPingerFunc 覆盖 PingerFunc 适配器。
func TestPingerFunc(t *testing.T) {
	called := false
	var pf Pinger = PingerFunc(func(n NodeState) error { called = true; return nil })
	if err := pf.Ping(NodeState{ID: "x"}); err != nil || !called {
		t.Fatal("PingerFunc 应被调用并返回 nil")
	}
}

// TestHealthCheckOnceThreshold 覆盖单轮探活按阈值判定上下线。
func TestHealthCheckOnceThreshold(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("p", "ap", RolePrimary)
	c.AddNode("s", "as", RoleSecondary)

	pinger := newScriptedPinger()
	pinger.setFail("s", true)
	hc := NewHealthChecker(c, pinger, HealthCheckerConfig{FailThreshold: 2}, NewMetrics())

	// 第一轮：s 失败一次，未达阈值。
	hc.CheckOnce()
	if n, _ := c.Get("s"); n.Health == HealthDown {
		t.Fatal("首轮失败不应立即 Down")
	}
	// 第二轮：达阈值 → Down。
	down := hc.CheckOnce()
	if n, _ := c.Get("s"); n.Health != HealthDown {
		t.Fatal("第二轮应判定 s 为 Down")
	}
	if down < 1 {
		t.Fatal("应报告至少 1 个 Down 节点")
	}
	// p 一直健康。
	if n, _ := c.Get("p"); n.Health != HealthUp {
		t.Fatal("p 应为健康")
	}
}

// TestHealthOnPrimaryDownCallback 覆盖 primary 下线触发回调。
func TestHealthOnPrimaryDownCallback(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("p", "ap", RolePrimary)

	pinger := newScriptedPinger()
	pinger.setFail("p", true)
	hc := NewHealthChecker(c, pinger, HealthCheckerConfig{FailThreshold: 1}, nil)

	var got string
	var mu sync.Mutex
	hc.OnPrimaryDown(func(id string) {
		mu.Lock()
		got = id
		mu.Unlock()
	})
	hc.CheckOnce() // 阈值 1，一次失败即 Down 并回调
	mu.Lock()
	defer mu.Unlock()
	if got != "p" {
		t.Fatalf("primary 下线应回调，得到 %q", got)
	}
}

// TestHealthStartStop 覆盖后台探活循环的启停与幂等。
func TestHealthStartStop(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("s", "as", RoleSecondary)
	pinger := newScriptedPinger()
	hc := NewHealthChecker(c, pinger, HealthCheckerConfig{Interval: 10 * time.Millisecond, FailThreshold: 1}, nil)

	hc.Start()
	hc.Start() // 幂等
	// 等待若干轮探活，s 应被标记健康。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if n, _ := c.Get("s"); n.Health == HealthUp {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n, _ := c.Get("s"); n.Health != HealthUp {
		t.Fatal("后台探活应标记 s 健康")
	}
	hc.Stop()
	hc.Stop() // 幂等
}

// TestHealthDefaultsApplied 覆盖非法配置回退默认值。
func TestHealthDefaultsApplied(t *testing.T) {
	c := NewClusterState(0)
	hc := NewHealthChecker(c, newScriptedPinger(), HealthCheckerConfig{Interval: 0, FailThreshold: 0}, nil)
	if hc.cfg.Interval != time.Second || hc.cfg.FailThreshold != 3 {
		t.Fatalf("默认值未生效: %+v", hc.cfg)
	}
}
