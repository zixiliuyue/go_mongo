// Package raft 的集群装配辅助：在一个内存网络上快速搭建 N 节点 Raft 集群。
//
// 该辅助主要服务于测试与本地演示：它创建 N 个互为 peer 的节点，全部注册到同一个
// MemoryNetwork 上，便于通过 Isolate/Reconnect 模拟网络分区与节点故障。
package raft

import "fmt"

// Cluster 表示一组在内存网络上互联的 Raft 节点。
type Cluster struct {
	Network *MemoryNetwork   // 承载所有节点的内存网络
	Nodes   map[string]*Node // 节点 ID -> 节点
	ids     []string         // 节点 ID 列表（稳定顺序）
}

// NewCluster 在内存网络上创建并启动一个 size 节点的 Raft 集群。
// 节点 ID 形如 "n0"、"n1"…；cfg 提供计时参数与回调（ID/Peers/Transport 由本函数填充）。
func NewCluster(size int, cfg Config) *Cluster {
	net := NewMemoryNetwork()
	c := &Cluster{Network: net, Nodes: make(map[string]*Node)}

	// 生成节点 ID 列表。
	for i := 0; i < size; i++ {
		c.ids = append(c.ids, fmt.Sprintf("n%d", i))
	}

	// 逐个创建节点：peers 为除自身外的其他节点，transport 绑定到内存网络。
	for _, id := range c.ids {
		peers := make([]string, 0, size-1)
		for _, other := range c.ids {
			if other != id {
				peers = append(peers, other)
			}
		}
		nodeCfg := cfg
		nodeCfg.ID = id
		nodeCfg.Peers = peers
		nodeCfg.Transport = net.transportFor(id)
		node := NewNode(nodeCfg)
		c.Nodes[id] = node
		net.register(id, node)
	}
	return c
}

// Start 启动集群内所有节点的后台循环。
func (c *Cluster) Start() {
	for _, id := range c.ids {
		c.Nodes[id].Start()
	}
}

// Stop 停止集群内所有节点。
func (c *Cluster) Stop() {
	for _, id := range c.ids {
		c.Nodes[id].Stop()
	}
}

// Leader 返回当前集群中的 leader 节点；若暂无（选举中/无多数派）返回 nil。
// 当存在多个自认为 leader 的节点（分区恢复瞬间）时，返回任期最高者。
func (c *Cluster) Leader() *Node {
	var leader *Node
	var maxTerm uint64
	for _, id := range c.ids {
		node := c.Nodes[id]
		if node.IsLeader() {
			if leader == nil || node.Term() > maxTerm {
				leader = node
				maxTerm = node.Term()
			}
		}
	}
	return leader
}

// LeaderCount 返回当前自认为 leader 的节点数量（用于检验“至多一个 leader”不变量）。
// 注意：分区恢复的极短瞬间可能出现旧 leader 尚未降级，属正常收敛过程。
func (c *Cluster) LeaderCount() int {
	count := 0
	for _, id := range c.ids {
		if c.Nodes[id].IsLeader() {
			count++
		}
	}
	return count
}
