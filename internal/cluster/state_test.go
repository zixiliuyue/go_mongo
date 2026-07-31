// Package cluster 的集群状态管理单元测试。
package cluster

import "testing"

// TestStateAddGetRemove 覆盖节点增删查与角色版本自增。
func TestStateAddGetRemove(t *testing.T) {
	c := NewClusterState(0)
	if !c.AddNode("n0", "a0", RolePrimary) {
		t.Fatal("首次添加应返回 true")
	}
	if c.AddNode("n0", "a0", RolePrimary) {
		t.Fatal("重复添加应返回 false")
	}
	n, ok := c.Get("n0")
	if !ok || n.ID != "n0" || n.Role != RolePrimary {
		t.Fatalf("Get 结果异常: %+v ok=%v", n, ok)
	}
	if _, ok := c.Get("missing"); ok {
		t.Fatal("不存在节点应返回 false")
	}
	if !c.RemoveNode("n0") {
		t.Fatal("移除已存在节点应返回 true")
	}
	if c.RemoveNode("n0") {
		t.Fatal("移除不存在节点应返回 false")
	}
}

// TestStateSetRoleHealthApplied 覆盖角色/健康/同步进度更新及不存在节点分支。
func TestStateSetRoleHealthApplied(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("n0", "a0", RoleSecondary)

	if !c.SetRole("n0", RolePrimary) {
		t.Fatal("SetRole 应成功")
	}
	if c.SetRole("x", RolePrimary) {
		t.Fatal("对不存在节点 SetRole 应返回 false")
	}
	if !c.SetHealth("n0", HealthUp) {
		t.Fatal("SetHealth 应成功")
	}
	if c.SetHealth("x", HealthUp) {
		t.Fatal("对不存在节点 SetHealth 应返回 false")
	}
	if !c.SetApplied("n0", 100) {
		t.Fatal("SetApplied 应成功")
	}
	// 较小的 applied 不应回退。
	c.SetApplied("n0", 50)
	n, _ := c.Get("n0")
	if n.AppliedOp != 100 {
		t.Fatalf("AppliedOp 不应回退，实际 %d", n.AppliedOp)
	}
	if c.SetApplied("x", 1) {
		t.Fatal("对不存在节点 SetApplied 应返回 false")
	}
}

// TestStateRecordProbe 覆盖探活阈值判定上下线。
func TestStateRecordProbe(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("n0", "a0", RoleSecondary)

	// 连续失败达阈值前保持非 Down。
	h, ok := c.RecordProbe("n0", false, 3)
	if !ok || h == HealthDown {
		t.Fatalf("首次失败不应立即 Down: %v", h)
	}
	c.RecordProbe("n0", false, 3)
	h, _ = c.RecordProbe("n0", false, 3) // 第三次达阈值
	if h != HealthDown {
		t.Fatalf("达到阈值应判定 Down，实际 %v", h)
	}
	// 成功一次即恢复 Up 并清零计数。
	h, _ = c.RecordProbe("n0", true, 3)
	if h != HealthUp {
		t.Fatalf("成功探活应恢复 Up，实际 %v", h)
	}
	// 不存在节点。
	if _, ok := c.RecordProbe("x", true, 3); ok {
		t.Fatal("对不存在节点 RecordProbe 应返回 false")
	}
}

// TestStateSnapshotAndPrimary 覆盖快照排序与 Primary 查询。
func TestStateSnapshotAndPrimary(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("n2", "a2", RoleSecondary)
	c.AddNode("n0", "a0", RolePrimary)
	c.AddNode("n1", "a1", RoleSecondary)

	snap := c.Snapshot()
	if len(snap) != 3 || snap[0].ID != "n0" || snap[2].ID != "n2" {
		t.Fatalf("快照应按 ID 升序，实际 %+v", snap)
	}
	p, ok := c.Primary()
	if !ok || p.ID != "n0" {
		t.Fatalf("Primary 应为 n0，实际 %+v ok=%v", p, ok)
	}

	// 无主节点场景。
	c2 := NewClusterState(0)
	c2.AddNode("s", "as", RoleSecondary)
	if _, ok := c2.Primary(); ok {
		t.Fatal("无主节点应返回 false")
	}
}

// TestHealthySecondariesWithLagFilter 覆盖健康从节点筛选与同步延迟过滤。
func TestHealthySecondariesWithLagFilter(t *testing.T) {
	c := NewClusterState(10) // 同步落后阈值 10
	c.AddNode("p", "ap", RolePrimary)
	c.AddNode("s1", "a1", RoleSecondary)
	c.AddNode("s2", "a2", RoleSecondary)
	c.AddNode("s3", "a3", RoleSecondary)

	c.SetApplied("p", 100)
	c.SetHealth("s1", HealthUp)
	c.SetApplied("s1", 95) // 落后 5，允许
	c.SetHealth("s2", HealthUp)
	c.SetApplied("s2", 80) // 落后 20，超阈值，排除
	// s3 保持 HealthUnknown，排除

	got := c.HealthySecondaries()
	if len(got) != 1 || got[0].ID != "s1" {
		t.Fatalf("仅 s1 应满足条件，实际 %+v", got)
	}

	// 不启用延迟过滤时，s1/s2 都应返回（健康）。
	c2 := NewClusterState(0)
	c2.AddNode("p", "ap", RolePrimary)
	c2.AddNode("s1", "a1", RoleSecondary)
	c2.AddNode("s2", "a2", RoleSecondary)
	c2.SetHealth("s1", HealthUp)
	c2.SetHealth("s2", HealthUp)
	if len(c2.HealthySecondaries()) != 2 {
		t.Fatal("不过滤时应返回 2 个健康从节点")
	}
}

// TestRoleStringHealthString 覆盖枚举字符串。
func TestRoleStringHealthString(t *testing.T) {
	if RolePrimary.String() != "primary" || RoleSecondary.String() != "secondary" || Role(9).String() != "unknown" {
		t.Fatal("Role.String 异常")
	}
	if HealthUp.String() != "up" || HealthDown.String() != "down" || HealthUnknown.String() != "unknown" {
		t.Fatal("Health.String 异常")
	}
}
