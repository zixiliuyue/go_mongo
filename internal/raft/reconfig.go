// Package raft 的运行时成员变更（reconfiguration）。
//
// 背景与动机：
//
//	生产副本集需要在不停机的前提下增删节点（扩容 / 替换故障机）。Raft 通过“成员变更”
//	支持这一点。完整方案有两类：联合共识（joint consensus，C-old,new）与单节点变更
//	（single-server change）。本实现采用更简单、教学更清晰的**单节点变更**：每次只增
//	或只删一个节点，从而保证“旧多数派与新多数派必然相交”，避免出现两个不相交多数派
//	同时选主导致脑裂。
//
// 安全约束（对齐 Raft 论文 §6 的单节点变更）：
//   - 每次仅变更一个节点（AddPeer/RemovePeer 单个 ID）；
//   - 幂等：添加已存在 / 删除不存在的节点直接成功返回；
//   - 变更立即生效于本节点的 peers 视图，后续心跳/选举/多数派计算随之更新
//     （broadcastHeartbeat、becomeLeader、advanceCommitIndex 均在锁内读取 peers）；
//   - 不允许把集群缩减到 0 个节点（至少保留自身）。
//
// 说明：本实现将“成员配置”作为节点运行时状态直接调整（配合上层协调下发到各节点），
// 而非把配置变更作为特殊日志条目走复制——这是为教学清晰所做的简化取舍，与项目
// 既有“异步 oplog 复制数据、Raft 负责选主”的分层一致。
package raft

// Members 返回当前集群成员 ID 列表（含自身），按“自身 + peers”顺序，供运维查询。
func (n *Node) Members() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]string, 0, len(n.peers)+1)
	out = append(out, n.id)
	out = append(out, n.peers...)
	return out
}

// Peers 返回当前 peer ID 列表（不含自身）的快照。
func (n *Node) Peers() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string{}, n.peers...)
}

// AddPeer 运行时向集群加入一个节点（单节点变更）。
//
// 返回 true 表示确有新增；节点已存在或等于自身 ID 时为幂等成功（返回 false）。
// 若本节点是 leader，则为新 peer 初始化 nextIndex/matchIndex，使下一轮心跳即开始
// 向其复制日志。
func (n *Node) AddPeer(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if id == "" || id == n.id {
		return false // 非法或自身，幂等成功
	}
	for _, p := range n.peers {
		if p == id {
			return false // 已存在
		}
	}
	n.peers = append(n.peers, id)
	// leader 需为新成员初始化复制进度：从最后一条日志之后开始尝试。
	if n.role == Leader {
		n.nextIndex[id] = len(n.log)
		n.matchIndex[id] = 0
	}
	return true
}

// RemovePeer 运行时从集群移除一个节点（单节点变更）。
//
// 返回 true 表示确有移除；节点不存在时为幂等成功（返回 false）。移除后其复制进度
// 一并清理，多数派计算（majority）随 peers 缩小而更新。不能移除自身。
func (n *Node) RemovePeer(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if id == "" || id == n.id {
		return false // 不允许移除自身
	}
	idx := -1
	for i, p := range n.peers {
		if p == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false // 不存在
	}
	n.peers = append(n.peers[:idx], n.peers[idx+1:]...)
	delete(n.nextIndex, id)
	delete(n.matchIndex, id)
	return true
}
