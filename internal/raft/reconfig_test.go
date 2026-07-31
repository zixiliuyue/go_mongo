// Package raft 的运行时成员变更测试。
package raft

import (
	"testing"
	"time"
)

// noopStub 是不触发任何逻辑的 Transport 桩（成员变更单测无需真实 RPC）。
func noopStub() *stubTransport {
	return &stubTransport{
		voteFn: func(string, *RequestVoteArgs) (*RequestVoteReply, error) {
			return &RequestVoteReply{}, nil
		},
		appendFn: func(string, *AppendEntriesArgs) (*AppendEntriesReply, error) {
			return &AppendEntriesReply{}, nil
		},
	}
}

// TestReconfigAddPeer 验证 AddPeer 新增节点、幂等。
func TestReconfigAddPeer(t *testing.T) {
	n := NewNode(Config{ID: "n0", Peers: []string{"n1"}, Transport: noopStub()})

	if !n.AddPeer("n2") {
		t.Fatal("首次添加 n2 应返回 true")
	}
	m := n.Members()
	if len(m) != 3 {
		t.Fatalf("添加后成员数应为 3，实际 %d: %v", len(m), m)
	}
	// 幂等：再次添加返回 false。
	if n.AddPeer("n2") {
		t.Fatal("重复添加应返回 false")
	}
	// 添加自身不生效。
	if n.AddPeer("n0") {
		t.Fatal("添加自身应返回 false")
	}
	// 添加空字符串不生效。
	if n.AddPeer("") {
		t.Fatal("添加空字符串应返回 false")
	}
}

// TestReconfigRemovePeer 验证 RemovePeer 移除节点、幂等。
func TestReconfigRemovePeer(t *testing.T) {
	n := NewNode(Config{ID: "n0", Peers: []string{"n1", "n2"}, Transport: noopStub()})

	if !n.RemovePeer("n1") {
		t.Fatal("首次移除 n1 应返回 true")
	}
	m := n.Members()
	if len(m) != 2 {
		t.Fatalf("移除后成员数应为 2，实际 %d: %v", len(m), m)
	}
	// 幂等。
	if n.RemovePeer("n1") {
		t.Fatal("重复移除应返回 false")
	}
	// 不能移除自身。
	if n.RemovePeer("n0") {
		t.Fatal("不能移除自身")
	}
}

// TestReconfigPeers 验证 Peers() 返回的副本独立于原始切片。
func TestReconfigPeers(t *testing.T) {
	n := NewNode(Config{ID: "n0", Peers: []string{"n1", "n2"}, Transport: noopStub()})
	ps := n.Peers()
	if len(ps) != 2 {
		t.Fatalf("peers 应为 2，实际 %d", len(ps))
	}
	// 修改副本不应影响内部状态。
	ps[0] = "hacked"
	if n.Peers()[0] != "n1" {
		t.Fatal("Peers 应返回快照，修改副本不应影响内部")
	}
}

// TestReconfigAddPeerAsLeader 验证在真实集群的 leader 上做成员变更（移除一个 peer）。
func TestReconfigAddPeerAsLeader(t *testing.T) {
	c := NewCluster(3, fastConfig())
	c.Start()
	defer c.Stop()

	if !waitFor(3*time.Second, func() bool { return c.Leader() != nil }) {
		t.Fatal("集群应选出 leader")
	}
	leader := c.Leader()

	// leader 初始应有 2 个 peer（3 节点集群）。
	if len(leader.Peers()) != 2 {
		t.Fatalf("leader 初始 peer 应为 2，实际 %v", leader.Peers())
	}

	// 在 leader 上移除一个 peer（单节点变更），成员应缩减为 2。
	victim := leader.Peers()[0]
	if !leader.RemovePeer(victim) {
		t.Fatalf("移除 %s 应成功", victim)
	}
	if len(leader.Members()) != 2 {
		t.Fatalf("移除后成员应为 2，实际 %v", leader.Members())
	}

	// 再添加回来（幂等接口），成员恢复为 3。
	if !leader.AddPeer(victim) {
		t.Fatalf("重新添加 %s 应成功", victim)
	}
	if len(leader.Members()) != 3 {
		t.Fatalf("重新添加后成员应为 3，实际 %v", leader.Members())
	}
	// leader 应保持稳定（移除的是少数派节点，不影响多数派）。
	if !waitFor(time.Second, func() bool { return c.LeaderCount() >= 1 }) {
		t.Fatal("成员变更后集群应仍有 leader")
	}
}
