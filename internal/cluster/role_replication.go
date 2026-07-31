// Package cluster 的角色复制机制。
//
// 目标：确保集群中所有节点对“谁是 primary、谁是 secondary”有一致认知。
//
// 机制：角色配置带一个单调递增的版本号（epoch）。每当发生角色变更（提升/降级/
// 成员增删），持有权威视图的节点（通常是当前 primary 或协调者）生成一份
// RoleView（角色视图 = epoch + 各节点角色映射），通过 Transport 广播给其他节点；
// 接收方用 ApplyRoleView 合并：仅当收到的 epoch 严格大于本地 epoch 时才接受并覆盖，
// 从而实现“高版本覆盖低版本”，避免陈旧视图回退，保证最终一致的角色认知。
//
// 该机制与底层数据复制（oplog 重放）解耦：这里只同步“角色元数据”，数据同步仍由
// 引擎层的 Replicator 负责。
package cluster

import "sync"

// RoleAssignment 是角色视图中单个节点的角色分配。
type RoleAssignment struct {
	ID   string // 节点 ID
	Addr string // 节点地址
	Role Role   // 分配的角色
}

// RoleView 是一份带版本号的完整角色视图，用于节点间广播同步。
type RoleView struct {
	Epoch       uint64           // 视图版本号（单调递增，高版本覆盖低版本）
	Assignments []RoleAssignment // 各节点的角色分配
}

// RoleTransport 抽象角色视图的节点间传输，便于替换实现与测试。
type RoleTransport interface {
	// SendRoleView 向目标节点发送一份角色视图。目标不可达应返回 error（不阻塞）。
	SendRoleView(target string, view RoleView) error
}

// ExportRoleView 从集群状态导出当前角色视图（供权威节点广播）。
func (c *ClusterState) ExportRoleView() RoleView {
	c.mu.RLock()
	defer c.mu.RUnlock()
	view := RoleView{Epoch: c.roleEpoch}
	for _, n := range c.nodes {
		view.Assignments = append(view.Assignments, RoleAssignment{ID: n.ID, Addr: n.Addr, Role: n.Role})
	}
	return view
}

// ApplyRoleView 合并收到的角色视图（角色复制的接收端）。
//
// 仅当 view.Epoch 严格大于本地 roleEpoch 时才接受：更新本地 roleEpoch，并把视图中
// 的角色分配应用到对应节点（缺失的节点按视图补建，保留其健康/同步进度）。
// 返回是否发生了应用（false 表示收到的是陈旧或同版本视图，被忽略）。
func (c *ClusterState) ApplyRoleView(view RoleView) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if view.Epoch <= c.roleEpoch {
		return false // 陈旧或同版本视图：忽略，避免角色认知回退
	}
	c.roleEpoch = view.Epoch
	for _, a := range view.Assignments {
		if n, ok := c.nodes[a.ID]; ok {
			n.Role = a.Role
			if a.Addr != "" {
				n.Addr = a.Addr
			}
		} else {
			// 视图中出现本地未知的节点：补建（健康未知，待探活确认）。
			c.nodes[a.ID] = &NodeState{ID: a.ID, Addr: a.Addr, Role: a.Role, Health: HealthUnknown}
		}
	}
	return true
}

// RoleReplicator 负责把权威角色视图广播到集群其他节点。
type RoleReplicator struct {
	state     *ClusterState
	transport RoleTransport
	selfID    string

	mu      sync.Mutex
	lastErr map[string]error // 目标节点 -> 最近一次广播错误（用于观测）
}

// NewRoleReplicator 创建角色复制器。selfID 为本节点 ID（广播时跳过自身）。
func NewRoleReplicator(state *ClusterState, transport RoleTransport, selfID string) *RoleReplicator {
	return &RoleReplicator{
		state:     state,
		transport: transport,
		selfID:    selfID,
		lastErr:   make(map[string]error),
	}
}

// Broadcast 将当前角色视图广播给除自身外的所有节点。
// 返回成功送达的节点数；单个节点失败不影响其余节点（错误记录在 lastErr 中）。
func (r *RoleReplicator) Broadcast() int {
	view := r.state.ExportRoleView()
	targets := r.state.Snapshot()

	sent := 0
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range targets {
		if n.ID == r.selfID {
			continue // 跳过自身
		}
		if err := r.transport.SendRoleView(n.ID, view); err != nil {
			r.lastErr[n.ID] = err
			continue
		}
		delete(r.lastErr, n.ID)
		sent++
	}
	return sent
}

// LastError 返回对某目标节点最近一次广播的错误（无错误时为 nil）。
func (r *RoleReplicator) LastError(target string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastErr[target]
}
