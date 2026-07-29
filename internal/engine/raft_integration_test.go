// Package engine 的 Raft 集成测试：验证 Raft 角色变化正确驱动引擎读写权限切换。
package engine

import (
	"testing"
	"time"

	"github.com/gomongo/godb/internal/raft"
)

// TestRaftLeaderPromotesEngine 验证 Raft 选出 leader 后，对应引擎被提升为可写主节点。
func TestRaftLeaderPromotesEngine(t *testing.T) {
	// 构造 3 节点内存网络，每个节点绑定一个独立引擎。
	net := raft.NewMemoryNetwork()
	ids := []string{"n0", "n1", "n2"}
	engines := make(map[string]*Engine)
	nodes := make(map[string]*raft.Node)

	for _, id := range ids {
		eng := newReplTestEngine(t)
		// 初始都设为从节点（只读），等待 Raft 选主后再提升。
		eng.Demote()
		engines[id] = eng

		peers := []string{}
		for _, o := range ids {
			if o != id {
				peers = append(peers, o)
			}
		}
		node := NewRaftNode(eng, raft.Config{
			ID:                 id,
			Peers:              peers,
			Transport:          net.TransportFor(id),
			HeartbeatInterval:  20 * time.Millisecond,
			ElectionTimeoutMin: 60 * time.Millisecond,
		})
		nodes[id] = node
		net.Register(id, node)
	}

	for _, id := range ids {
		nodes[id].Start()
	}
	defer func() {
		for _, id := range ids {
			nodes[id].Stop()
		}
	}()

	// 等待选出 leader，且其对应引擎变为可写（primary）。
	if !waitForCond(3*time.Second, func() bool {
		for _, id := range ids {
			if nodes[id].IsLeader() && engines[id].IsPrimary() {
				return true
			}
		}
		return false
	}) {
		t.Fatal("Raft 选出 leader 后，对应引擎应被提升为可写主节点")
	}

	// 非 leader 节点对应的引擎应保持只读（secondary）。
	if !waitForCond(2*time.Second, func() bool {
		for _, id := range ids {
			if !nodes[id].IsLeader() && engines[id].IsPrimary() {
				return false // 存在非 leader 却可写，未收敛
			}
		}
		return true
	}) {
		t.Fatal("非 leader 节点的引擎应保持只读")
	}
}

// waitForCond 轮询 cond 直到为 true 或超时。
func waitForCond(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}
