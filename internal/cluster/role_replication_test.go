// Package cluster 的角色复制机制单元测试。
package cluster

import (
	"errors"
	"testing"
)

// fakeRoleTransport 是可编程的角色视图传输桩。
type fakeRoleTransport struct {
	received map[string][]RoleView // 目标 -> 收到的视图列表
	failFor  map[string]bool       // 对哪些目标返回错误
}

func newFakeRoleTransport() *fakeRoleTransport {
	return &fakeRoleTransport{received: make(map[string][]RoleView), failFor: make(map[string]bool)}
}

func (f *fakeRoleTransport) SendRoleView(target string, view RoleView) error {
	if f.failFor[target] {
		return errors.New("目标不可达")
	}
	f.received[target] = append(f.received[target], view)
	return nil
}

// TestApplyRoleViewEpochWins 覆盖高版本覆盖、低版本忽略、同版本忽略。
func TestApplyRoleViewEpochWins(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("n0", "a0", RoleSecondary) // 初始 epoch 会自增

	base := c.RoleEpoch()
	// 更高版本视图：应用。
	ok := c.ApplyRoleView(RoleView{Epoch: base + 5, Assignments: []RoleAssignment{
		{ID: "n0", Addr: "a0", Role: RolePrimary},
		{ID: "n1", Addr: "a1", Role: RoleSecondary}, // 未知节点应补建
	}})
	if !ok {
		t.Fatal("更高版本视图应被应用")
	}
	n0, _ := c.Get("n0")
	if n0.Role != RolePrimary {
		t.Fatal("n0 角色应更新为 primary")
	}
	if n1, ok := c.Get("n1"); !ok || n1.Role != RoleSecondary {
		t.Fatal("未知节点 n1 应被补建为 secondary")
	}

	// 同版本视图：忽略。
	if c.ApplyRoleView(RoleView{Epoch: c.RoleEpoch()}) {
		t.Fatal("同版本视图应被忽略")
	}
	// 更低版本视图：忽略，且不回退角色。
	if c.ApplyRoleView(RoleView{Epoch: 1, Assignments: []RoleAssignment{{ID: "n0", Role: RoleSecondary}}}) {
		t.Fatal("低版本视图应被忽略")
	}
	n0after, _ := c.Get("n0")
	if n0after.Role != RolePrimary {
		t.Fatal("低版本视图不应导致角色回退")
	}
}

// TestExportRoleView 覆盖角色视图导出。
func TestExportRoleView(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("n0", "a0", RolePrimary)
	c.AddNode("n1", "a1", RoleSecondary)
	view := c.ExportRoleView()
	if view.Epoch == 0 || len(view.Assignments) != 2 {
		t.Fatalf("导出视图异常: %+v", view)
	}
}

// TestRoleReplicatorBroadcast 覆盖广播成功、跳过自身、单节点失败不影响其余。
func TestRoleReplicatorBroadcast(t *testing.T) {
	c := NewClusterState(0)
	c.AddNode("n0", "a0", RolePrimary)
	c.AddNode("n1", "a1", RoleSecondary)
	c.AddNode("n2", "a2", RoleSecondary)

	tr := newFakeRoleTransport()
	tr.failFor["n2"] = true // n2 不可达
	rr := NewRoleReplicator(c, tr, "n0")

	sent := rr.Broadcast()
	// 跳过自身 n0，n1 成功，n2 失败 → sent=1。
	if sent != 1 {
		t.Fatalf("应成功广播 1 个节点，实际 %d", sent)
	}
	if len(tr.received["n1"]) != 1 {
		t.Fatal("n1 应收到 1 份视图")
	}
	if _, ok := tr.received["n0"]; ok {
		t.Fatal("不应向自身广播")
	}
	if rr.LastError("n2") == nil {
		t.Fatal("n2 应记录广播错误")
	}
	if rr.LastError("n1") != nil {
		t.Fatal("n1 不应有错误")
	}

	// n2 恢复后再广播，错误应被清除。
	tr.failFor["n2"] = false
	rr.Broadcast()
	if rr.LastError("n2") != nil {
		t.Fatal("n2 恢复后错误应清除")
	}
}
