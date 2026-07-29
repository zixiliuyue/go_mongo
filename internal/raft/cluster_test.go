// Package raft 的集成测试：多节点集群的选举、故障重选、分区仲裁与多数派提交。
//
// 这些测试使用较短的计时参数以加速收敛，并通过 MemoryNetwork 的 Isolate/Reconnect
// 精确模拟网络分区与节点故障。为容忍调度抖动，测试用 waitFor 轮询等待收敛。
package raft

import (
	"testing"
	"time"
)

// fastConfig 返回加速收敛的计时配置，用于集成测试。
func fastConfig() Config {
	return Config{
		HeartbeatInterval:  20 * time.Millisecond,
		ElectionTimeoutMin: 60 * time.Millisecond,
	}
}

// waitFor 轮询 cond 直到为 true 或超时；超时返回 false。
func waitFor(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

// TestClusterElectsSingleLeader 验证集群启动后能选出唯一 leader。
func TestClusterElectsSingleLeader(t *testing.T) {
	c := NewCluster(3, fastConfig())
	c.Start()
	defer c.Stop()

	if !waitFor(3*time.Second, func() bool { return c.Leader() != nil }) {
		t.Fatal("集群应在超时内选出 leader")
	}
	// 稳定后应恰好有一个 leader。
	if !waitFor(time.Second, func() bool { return c.LeaderCount() == 1 }) {
		t.Fatalf("应恰好有 1 个 leader，实际 %d", c.LeaderCount())
	}
}

// TestLeaderFailoverReelection 验证 leader 故障后剩余节点重新选主。
func TestLeaderFailoverReelection(t *testing.T) {
	c := NewCluster(3, fastConfig())
	c.Start()
	defer c.Stop()

	if !waitFor(3*time.Second, func() bool { return c.Leader() != nil }) {
		t.Fatal("初始应选出 leader")
	}
	oldLeader := c.Leader()
	oldTerm := oldLeader.Term()

	// 隔离旧 leader（模拟宕机/分区）。
	c.Network.Isolate(oldLeader.id)

	// 剩余 2 节点（构成多数派）应选出新 leader，且任期更高。
	if !waitFor(3*time.Second, func() bool {
		l := c.leaderAmong(c.otherIDs(oldLeader.id))
		return l != nil && l.Term() > oldTerm
	}) {
		t.Fatal("旧 leader 故障后应选出更高任期的新 leader")
	}
}

// TestMinorityPartitionCannotCommit 验证少数派分区无法达成多数派、无法提交新日志。
//
// 说明：被隔离的“旧 leader”在本地仍可能保持 leader 角色（直到重连看到更高任期），
// 这是 Raft 的正常行为；真正的安全性在于——少数派无法凑齐多数派，因此无法提交
// 任何新日志，也无法选出“更高任期”的新 leader。本测试据此断言。
func TestMinorityPartitionCannotCommit(t *testing.T) {
	c := NewCluster(5, fastConfig())
	c.Start()
	defer c.Stop()

	if !waitFor(3*time.Second, func() bool { return c.Leader() != nil }) {
		t.Fatal("初始应选出 leader")
	}

	// 隔离两个节点（少数派：2 < 3）。
	c.Network.Isolate("n0")
	c.Network.Isolate("n1")

	// 在被隔离节点上尝试提案：即使某个恰好是旧 leader 能受理，也永远无法提交（缺多数派）。
	for _, id := range []string{"n0", "n1"} {
		node := c.Nodes[id]
		if ok, idx, _ := node.Propose([]byte("x")); ok {
			if node.WaitCommit(idx, 500*time.Millisecond) {
				t.Fatalf("少数派节点 %s 的提案不应被提交", id)
			}
		}
	}

	// 多数派分区（n2/n3/n4）应能选出 leader 并成功提交。
	if !waitFor(3*time.Second, func() bool {
		return c.leaderAmong([]string{"n2", "n3", "n4"}) != nil
	}) {
		t.Fatal("多数派分区应能选出 leader")
	}
	majLeader := c.leaderAmong([]string{"n2", "n3", "n4"})
	ok, idx, err := majLeader.Propose([]byte("committed"))
	if err != nil || !ok {
		t.Fatalf("多数派 leader 应受理提案: ok=%v err=%v", ok, err)
	}
	if !majLeader.WaitCommit(idx, 3*time.Second) {
		t.Fatal("多数派分区的提案应能提交")
	}
}

// TestMajorityCommit 验证 leader 提案经多数派复制后被提交。
func TestMajorityCommit(t *testing.T) {
	c := NewCluster(3, fastConfig())
	c.Start()
	defer c.Stop()

	if !waitFor(3*time.Second, func() bool { return c.Leader() != nil }) {
		t.Fatal("应选出 leader")
	}
	leader := c.Leader()

	// 提交一条命令。
	ok, idx, err := leader.Propose([]byte("hello"))
	if err != nil || !ok {
		t.Fatalf("leader 应受理提案: ok=%v err=%v", ok, err)
	}
	// 等待该索引被多数派提交。
	if !leader.WaitCommit(idx, 3*time.Second) {
		t.Fatal("提案应在超时内被多数派提交")
	}
	// 多数派节点应最终复制到该日志（提交点推进）。
	if !waitFor(3*time.Second, func() bool {
		committed := 0
		for _, id := range c.ids {
			if c.Nodes[id].CommitIndex() >= idx {
				committed++
			}
		}
		return committed >= c.Nodes[leader.id].majority()
	}) {
		t.Fatal("多数派节点应推进 commitIndex 到提案索引")
	}
}

// TestNonLeaderProposeRejected 验证非 leader 节点拒绝提案。
func TestNonLeaderProposeRejected(t *testing.T) {
	c := NewCluster(3, fastConfig())
	c.Start()
	defer c.Stop()

	if !waitFor(3*time.Second, func() bool { return c.Leader() != nil }) {
		t.Fatal("应选出 leader")
	}
	leader := c.Leader()
	// 找一个 follower。
	var follower *Node
	for _, id := range c.ids {
		if c.Nodes[id] != leader && !c.Nodes[id].IsLeader() {
			follower = c.Nodes[id]
			break
		}
	}
	if follower == nil {
		t.Fatal("应存在 follower")
	}
	if ok, _, _ := follower.Propose([]byte("x")); ok {
		t.Fatal("follower 不应受理提案")
	}
}

// TestPartitionHealsSingleLeader 验证分区恢复后集群收敛到单一 leader。
func TestPartitionHealsSingleLeader(t *testing.T) {
	c := NewCluster(3, fastConfig())
	c.Start()
	defer c.Stop()

	if !waitFor(3*time.Second, func() bool { return c.Leader() != nil }) {
		t.Fatal("初始应选出 leader")
	}
	oldLeader := c.Leader()
	c.Network.Isolate(oldLeader.id)

	// 多数派选出新 leader。
	if !waitFor(3*time.Second, func() bool {
		return c.leaderAmong(c.otherIDs(oldLeader.id)) != nil
	}) {
		t.Fatal("应选出新 leader")
	}

	// 恢复旧 leader 网络。
	c.Network.Reconnect(oldLeader.id)

	// 收敛后应恰好有一个 leader（旧 leader 因更高任期降级）。
	if !waitFor(3*time.Second, func() bool { return c.LeaderCount() == 1 }) {
		t.Fatalf("分区恢复后应收敛到 1 个 leader，实际 %d", c.LeaderCount())
	}
}

// ---- 集群测试辅助 ----

// otherIDs 返回除 exclude 外的所有节点 ID。
func (c *Cluster) otherIDs(exclude string) []string {
	var out []string
	for _, id := range c.ids {
		if id != exclude {
			out = append(out, id)
		}
	}
	return out
}

// leaderAmong 在给定 ID 集合中查找 leader，返回任期最高者；无则返回 nil。
func (c *Cluster) leaderAmong(ids []string) *Node {
	var leader *Node
	var maxTerm uint64
	for _, id := range ids {
		node := c.Nodes[id]
		if node.IsLeader() && (leader == nil || node.Term() > maxTerm) {
			leader = node
			maxTerm = node.Term()
		}
	}
	return leader
}
