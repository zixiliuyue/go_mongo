// Package cluster 的故障提升单元测试。
package cluster

import (
	"testing"
)

// setupFailoverState 构造 1 primary + 3 secondary 的健康集群，secondary 有不同同步进度。
func setupFailoverState() *ClusterState {
	c := NewClusterState(0)
	c.AddNode("p", "ap", RolePrimary)
	c.SetHealth("p", HealthUp)
	c.SetApplied("p", 100)
	c.AddNode("s1", "a1", RoleSecondary)
	c.SetHealth("s1", HealthUp)
	c.SetApplied("s1", 90)
	c.AddNode("s2", "a2", RoleSecondary)
	c.SetHealth("s2", HealthUp)
	c.SetApplied("s2", 98) // 最新
	c.AddNode("s3", "a3", RoleSecondary)
	c.SetHealth("s3", HealthUp)
	c.SetApplied("s3", 95)
	return c
}

// TestPromoteAutoSelectsMostUpToDate 覆盖自动提升选择同步最新的从节点。
func TestPromoteAutoSelectsMostUpToDate(t *testing.T) {
	c := setupFailoverState()
	m := NewMetrics()
	fm := NewFailoverManager(c, m)

	ev, err := fm.PromoteAuto("p")
	if err != nil {
		t.Fatalf("自动提升应成功: %v", err)
	}
	// s2 同步进度最高（98），应被提升。
	if ev.NewPrimary != "s2" {
		t.Fatalf("应提升同步最新的 s2，实际 %s", ev.NewPrimary)
	}
	if ev.OldPrimary != "p" || !ev.Automatic {
		t.Fatalf("事件字段异常: %+v", ev)
	}
	// 校验状态：s2 为 primary，旧 p 降级为 secondary。
	if n, _ := c.Get("s2"); n.Role != RolePrimary {
		t.Fatal("s2 应为新 primary")
	}
	if n, _ := c.Get("p"); n.Role != RoleSecondary {
		t.Fatal("旧 primary p 应降级为 secondary")
	}
	// 指标：一次角色切换 + 一次自动提升。
	snap := m.Snapshot()
	if snap.RoleSwitches != 1 || snap.AutoPromotions != 1 {
		t.Fatalf("指标异常: %+v", snap)
	}
}

// TestPromoteAutoTieBreakByID 覆盖同步进度相同时按 ID 字典序取最小。
func TestPromoteAutoTieBreakByID(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("p", "ap", RolePrimary)
	c.SetHealth("p", HealthUp)
	c.AddNode("sb", "ab", RoleSecondary)
	c.SetHealth("sb", HealthUp)
	c.SetApplied("sb", 50)
	c.AddNode("sa", "aa", RoleSecondary)
	c.SetHealth("sa", HealthUp)
	c.SetApplied("sa", 50) // 与 sb 相同

	fm := NewFailoverManager(c, nil)
	ev, err := fm.PromoteAuto("p")
	if err != nil {
		t.Fatalf("提升应成功: %v", err)
	}
	if ev.NewPrimary != "sa" {
		t.Fatalf("同进度应取 ID 最小的 sa，实际 %s", ev.NewPrimary)
	}
}

// TestPromoteAutoNoCandidate 覆盖无健康从节点时返回 ErrNoCandidate。
func TestPromoteAutoNoCandidate(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("p", "ap", RolePrimary)
	c.SetHealth("p", HealthUp)
	// 一个不健康的从节点。
	c.AddNode("s", "as", RoleSecondary)
	c.SetHealth("s", HealthDown)

	fm := NewFailoverManager(c, nil)
	if _, err := fm.PromoteAuto("p"); err != ErrNoCandidate {
		t.Fatalf("应返回 ErrNoCandidate，实际 %v", err)
	}
}

// TestPromoteManual 覆盖手动提升成功与错误分支。
func TestPromoteManual(t *testing.T) {
	c := setupFailoverState()
	m := NewMetrics()
	fm := NewFailoverManager(c, m)

	// 手动提升 s1 成功。
	ev, err := fm.PromoteManual("s1")
	if err != nil {
		t.Fatalf("手动提升应成功: %v", err)
	}
	if ev.NewPrimary != "s1" || ev.Automatic {
		t.Fatalf("手动提升事件异常: %+v", ev)
	}
	if n, _ := c.Get("s1"); n.Role != RolePrimary {
		t.Fatal("s1 应为 primary")
	}
	if n, _ := c.Get("p"); n.Role != RoleSecondary {
		t.Fatal("旧 primary 应降级")
	}
	if m.Snapshot().ManualPromotions != 1 {
		t.Fatal("应记录一次手动提升")
	}

	// 提升已是 primary 的节点 → ErrAlreadyPrimary。
	if _, err := fm.PromoteManual("s1"); err != ErrAlreadyPrimary {
		t.Fatalf("应返回 ErrAlreadyPrimary，实际 %v", err)
	}
	// 提升不存在节点 → ErrNotSecondary。
	if _, err := fm.PromoteManual("nope"); err != ErrNotSecondary {
		t.Fatalf("应返回 ErrNotSecondary，实际 %v", err)
	}
	// 提升不健康的从节点 → ErrNotSecondary。
	c.SetHealth("s3", HealthDown)
	if _, err := fm.PromoteManual("s3"); err != ErrNotSecondary {
		t.Fatalf("不健康从节点应返回 ErrNotSecondary，实际 %v", err)
	}
}

// TestFailoverHookInvoked 覆盖提升后回调被触发。
func TestFailoverHookInvoked(t *testing.T) {
	c := setupFailoverState()
	fm := NewFailoverManager(c, nil)
	var gotEv PromotionEvent
	fm.SetHook(func(ev PromotionEvent) { gotEv = ev })
	fm.PromoteManual("s1")
	if gotEv.NewPrimary != "s1" {
		t.Fatalf("提升回调未正确触发: %+v", gotEv)
	}
}
