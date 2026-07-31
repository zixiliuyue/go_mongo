// Package cluster 的读路由单元测试。
package cluster

import (
	"testing"
)

// setupRouterState 构造含一个 primary 和若干健康 secondary 的集群状态。
func setupRouterState(secondaries int) *ClusterState {
	c := NewClusterState(0)
	c.AddNode("p", "ap", RolePrimary)
	c.SetHealth("p", HealthUp)
	for i := 0; i < secondaries; i++ {
		id := "s" + itoa(i)
		c.AddNode(id, "addr"+itoa(i), RoleSecondary)
		c.SetHealth(id, HealthUp)
	}
	return c
}

// TestRouterRoundRobin 覆盖轮询在从节点间均匀分发。
func TestRouterRoundRobin(t *testing.T) {
	c := setupRouterState(3)
	r := NewReadRouter(c, StrategyRoundRobin)

	counts := map[string]int{}
	for i := 0; i < 30; i++ {
		n, ok := r.Route("")
		if !ok {
			t.Fatal("应路由成功")
		}
		if n.Role != RoleSecondary {
			t.Fatal("应路由到从节点")
		}
		counts[n.ID]++
	}
	// 3 个从节点各应约 10 次（轮询严格均匀）。
	for id, cnt := range counts {
		if cnt != 10 {
			t.Fatalf("轮询应均匀分发，%s 得到 %d 次", id, cnt)
		}
	}
}

// TestRouterRandom 覆盖随机策略可路由（分布近似均匀，仅验证有效性与全覆盖）。
func TestRouterRandom(t *testing.T) {
	c := setupRouterState(3)
	r := NewReadRouter(c, StrategyRandom)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		n, ok := r.Route("")
		if !ok {
			t.Fatal("随机路由应成功")
		}
		seen[n.ID] = true
	}
	if len(seen) < 2 {
		t.Fatalf("随机路由应覆盖多个节点，实际 %d", len(seen))
	}
}

// TestRouterConsistentHashStickiness 覆盖一致性哈希的粘性（同键稳定落同节点）。
func TestRouterConsistentHashStickiness(t *testing.T) {
	c := setupRouterState(3)
	r := NewReadRouter(c, StrategyConsistentHash)

	// 同一 key 多次路由应稳定到同一节点。
	first, ok := r.Route("session-abc")
	if !ok {
		t.Fatal("应路由成功")
	}
	for i := 0; i < 20; i++ {
		n, _ := r.Route("session-abc")
		if n.ID != first.ID {
			t.Fatalf("一致性哈希应粘性路由，期望 %s 得到 %s", first.ID, n.ID)
		}
	}

	// 不同 key 应能分布到不同节点（验证并非恒定一个）。
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		n, _ := r.Route("key-" + itoa(i))
		seen[n.ID] = true
	}
	if len(seen) < 2 {
		t.Fatalf("不同 key 应分布到多个节点，实际 %d", len(seen))
	}
}

// TestRouterConsistentHashRemapMinimal 覆盖节点移除后大部分键映射保持稳定。
func TestRouterConsistentHashRemapMinimal(t *testing.T) {
	c := setupRouterState(4)
	r := NewReadRouter(c, StrategyConsistentHash)

	before := map[string]string{}
	keys := make([]string, 200)
	for i := range keys {
		keys[i] = "k-" + itoa(i)
		n, _ := r.Route(keys[i])
		before[keys[i]] = n.ID
	}

	// 移除一个从节点（模拟下线）。
	c.RemoveNode("s3")

	remapped := 0
	for _, k := range keys {
		n, _ := r.Route(k)
		if n.ID != before[k] {
			remapped++
		}
	}
	// 一致性哈希：移除 1/4 节点，重映射比例应远小于全量（宽松上界 50%）。
	if remapped > len(keys)/2 {
		t.Fatalf("一致性哈希重映射过多: %d/%d", remapped, len(keys))
	}
}

// TestRouterNoSecondaryFallback 覆盖无健康从节点时的回退行为。
func TestRouterNoSecondaryFallback(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("p", "ap", RolePrimary)
	c.SetHealth("p", HealthUp)

	// 不启用回退：应路由失败。
	r1 := NewReadRouter(c, StrategyRoundRobin)
	if _, ok := r1.Route(""); ok {
		t.Fatal("无从节点且不回退时应失败")
	}

	// 启用回退：应回退到 primary。
	r2 := NewReadRouter(c, StrategyRoundRobin, WithPrimaryFallback(true))
	n, ok := r2.Route("")
	if !ok || n.ID != "p" {
		t.Fatalf("应回退到 primary，实际 %+v ok=%v", n, ok)
	}

	// primary 也下线时回退失败。
	c.SetHealth("p", HealthDown)
	if _, ok := r2.Route(""); ok {
		t.Fatal("primary 下线时回退应失败")
	}
}

// TestRouterMetricsCount 覆盖路由分发计数被记录。
func TestRouterMetricsCount(t *testing.T) {
	c := setupRouterState(2)
	m := NewMetrics()
	r := NewReadRouter(c, StrategyRoundRobin, WithMetrics(m), WithHashReplicas(0))
	for i := 0; i < 4; i++ {
		r.Route("")
	}
	snap := m.Snapshot()
	total := int64(0)
	for _, v := range snap.RouteCounts {
		total += v
	}
	if total != 4 {
		t.Fatalf("路由计数应为 4，实际 %d", total)
	}
}

// TestRouterFallbackNoPrimary 覆盖启用回退但集群无 primary 时返回失败。
func TestRouterFallbackNoPrimary(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("s", "as", RoleSecondary) // 只有从节点，且不健康
	r := NewReadRouter(c, StrategyRoundRobin, WithPrimaryFallback(true))
	if _, ok := r.Route(""); ok {
		t.Fatal("无 primary 时回退应失败")
	}
}

// TestItoa 覆盖内部整数转字符串辅助（含 0 分支）。
func TestItoa(t *testing.T) {
	if itoa(0) != "0" || itoa(7) != "7" || itoa(1234) != "1234" {
		t.Fatal("itoa 结果错误")
	}
}
