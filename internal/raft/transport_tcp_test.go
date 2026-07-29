// Package raft 的 TCP 网络传输集成测试。
//
// 使用真实 TCP 回环（127.0.0.1 + 系统分配端口）搭建多节点 Raft 集群，
// 验证跨进程/跨节点通信下的选主与多数派提交，以及不可达节点的错误处理。
package raft

import (
	"fmt"
	"net"
	"testing"
	"time"
)

// freePort 申请一个空闲的本地 TCP 端口并返回其地址。
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("申请空闲端口失败: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// tcpNode 组合一个节点及其 TCP 传输，便于测试统一管理生命周期。
type tcpNode struct {
	node      *Node
	transport *TCPTransport
}

// buildTCPCluster 在真实 TCP 回环上搭建 size 节点集群并全部启动。
func buildTCPCluster(t *testing.T, size int) map[string]*tcpNode {
	t.Helper()
	ids := make([]string, size)
	addrs := make(map[string]string)
	for i := 0; i < size; i++ {
		id := fmt.Sprintf("n%d", i)
		ids[i] = id
		addrs[id] = freePort(t)
	}

	cluster := make(map[string]*tcpNode)
	for _, id := range ids {
		peers := []string{}
		peerAddrs := make(map[string]string)
		for _, other := range ids {
			if other != id {
				peers = append(peers, other)
				peerAddrs[other] = addrs[other]
			}
		}
		// 先创建传输（handler 稍后绑定为 node），再创建 node。
		var tn tcpNode
		node := NewNode(Config{
			ID:                 id,
			Peers:              peers,
			HeartbeatInterval:  30 * time.Millisecond,
			ElectionTimeoutMin: 100 * time.Millisecond,
		})
		transport := NewTCPTransport(addrs[id], peerAddrs, node)
		// 将 transport 注入 node（node 通过 transport 发 RPC）。
		node.transport = transport
		tn.node = node
		tn.transport = transport
		cluster[id] = &tn
	}

	// 先启动所有传输服务端，确保互相可达后再启动选举。
	for _, tn := range cluster {
		if err := tn.transport.Start(); err != nil {
			t.Fatalf("启动 TCP 传输失败: %v", err)
		}
	}
	for _, tn := range cluster {
		tn.node.Start()
	}
	return cluster
}

// stopTCPCluster 停止集群所有节点与传输。
func stopTCPCluster(cluster map[string]*tcpNode) {
	for _, tn := range cluster {
		tn.node.Stop()
	}
	for _, tn := range cluster {
		tn.transport.Stop()
	}
}

// TestTCPClusterElectsLeader 验证真实 TCP 通信下集群能选出唯一 leader。
func TestTCPClusterElectsLeader(t *testing.T) {
	cluster := buildTCPCluster(t, 3)
	defer stopTCPCluster(cluster)

	leaderElected := waitFor(5*time.Second, func() bool {
		count := 0
		for _, tn := range cluster {
			if tn.node.IsLeader() {
				count++
			}
		}
		return count == 1
	})
	if !leaderElected {
		t.Fatal("真实 TCP 集群应在超时内选出唯一 leader")
	}
}

// TestTCPClusterMajorityCommit 验证真实 TCP 通信下 leader 提案被多数派提交。
func TestTCPClusterMajorityCommit(t *testing.T) {
	cluster := buildTCPCluster(t, 3)
	defer stopTCPCluster(cluster)

	// 等待选出 leader。
	if !waitFor(5*time.Second, func() bool {
		for _, tn := range cluster {
			if tn.node.IsLeader() {
				return true
			}
		}
		return false
	}) {
		t.Fatal("应选出 leader")
	}

	// 找到 leader 并提交命令。
	var leader *Node
	for _, tn := range cluster {
		if tn.node.IsLeader() {
			leader = tn.node
			break
		}
	}
	ok, idx, err := leader.Propose([]byte("tcp-cmd"))
	if err != nil || !ok {
		t.Fatalf("leader 应受理提案: ok=%v err=%v", ok, err)
	}
	if !leader.WaitCommit(idx, 5*time.Second) {
		t.Fatal("提案应在超时内被多数派提交（经真实 TCP 复制）")
	}
}

// TestTCPTransportUnreachablePeer 验证向未知/不可达节点发 RPC 返回错误。
func TestTCPTransportUnreachablePeer(t *testing.T) {
	transport := NewTCPTransport("127.0.0.1:0", map[string]string{"nX": "127.0.0.1:1"}, nil)
	// 未知节点。
	if _, err := transport.SendRequestVote("unknown", &RequestVoteArgs{}); err == nil {
		t.Fatal("向未知节点发 RPC 应报错")
	}
	// 已知但不可达（端口 1 通常不可连）。
	if _, err := transport.SendAppendEntries("nX", &AppendEntriesArgs{}); err == nil {
		t.Fatal("向不可达节点发 RPC 应报错")
	}
}

// TestTCPTransportStartStopIdempotent 验证传输启停幂等且可正常关闭。
func TestTCPTransportStartStopIdempotent(t *testing.T) {
	addr := freePort(t)
	transport := NewTCPTransport(addr, nil, nil)
	if err := transport.Start(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	transport.Stop()
	transport.Stop() // 重复停止应安全
}
