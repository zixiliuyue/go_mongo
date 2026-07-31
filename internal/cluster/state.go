// Package cluster 实现分布式集群的节点角色管理：集群状态管理、角色状态复制、
// 从节点读路由（负载均衡 + 一致性哈希）、基于健康检查的自动/手动故障提升。
//
// 设计目标与验收指标（默认取值，可通过配置调整）：
//   - 高可用：primary 故障时自动将最新的健康 secondary 提升为新 primary；
//   - 最大中断时间 max_downtime < 5s：健康检查周期 1s、失败阈值 3 次，
//     检测到故障后立即提升，切换过程仅涉及内存状态翻转，耗时亚毫秒级；
//   - 一致性级别：最终一致（与底层异步 oplog 复制一致），读路由默认只路由到
//     被判定为“健康且同步延迟在阈值内”的 secondary，降低读到过旧数据的概率；
//   - 完整监控与日志：角色切换、探活结果、路由分布、切换耗时均有指标与日志。
//
// 本文件实现集群状态管理（ClusterState）：以线程安全的方式维护每个节点的角色、
// 健康状态与数据同步进度，并提供一致的状态快照供路由与故障提升决策使用。
package cluster

import (
	"sort"
	"sync"
	"time"
)

// Role 表示节点在集群中的角色。
type Role int32

const (
	// RolePrimary 主节点：可读可写，是复制事件源。
	RolePrimary Role = iota
	// RoleSecondary 从节点：只读，可承担读流量。
	RoleSecondary
)

// String 返回角色可读名称。
func (r Role) String() string {
	switch r {
	case RolePrimary:
		return "primary"
	case RoleSecondary:
		return "secondary"
	default:
		return "unknown"
	}
}

// Health 表示节点健康状态。
type Health int32

const (
	// HealthUnknown 初始未知（尚未完成首次探活）。
	HealthUnknown Health = iota
	// HealthUp 健康在线。
	HealthUp
	// HealthDown 判定为故障下线（连续探活失败达到阈值）。
	HealthDown
)

// String 返回健康状态可读名称。
func (h Health) String() string {
	switch h {
	case HealthUp:
		return "up"
	case HealthDown:
		return "down"
	default:
		return "unknown"
	}
}

// NodeState 是单个节点的完整状态视图。
type NodeState struct {
	ID          string    // 节点唯一 ID
	Addr        string    // 节点地址（host:port），供读路由连接使用
	Role        Role      // 当前角色
	Health      Health    // 当前健康状态
	AppliedOp   int64     // 已应用到的最大 oplog opTime（数据同步进度）
	LastContact time.Time // 最近一次成功探活/心跳时间
	failures    int       // 连续探活失败计数（内部，用于阈值判断）
}

// Clone 返回节点状态的浅拷贝（值类型字段，安全用于对外快照）。
func (n NodeState) Clone() NodeState { return n }

// ClusterState 线程安全地维护集群内所有节点的角色/健康/同步状态。
//
// 它是路由与故障提升决策的“单一事实来源”：所有读写都在内部互斥锁保护下进行，
// 对外只暴露状态快照（值拷贝），避免调用方持有内部引用导致数据竞争。
type ClusterState struct {
	mu    sync.RWMutex
	nodes map[string]*NodeState // 节点 ID -> 状态
	// roleEpoch 是角色配置的单调版本号：每次角色变更自增，用于角色复制时的
	// “高版本覆盖低版本”，保证各节点对角色的一致认知（详见 role_replication.go）。
	roleEpoch uint64
	// syncLagThreshold 是判定 secondary “可参与读” 的最大允许同步落后量
	//（以 opTime 差值衡量）。primary.AppliedOp - secondary.AppliedOp 超过它则
	// 认为该 secondary 数据过旧，暂不路由读到它。
	syncLagThreshold int64
}

// NewClusterState 创建空的集群状态。syncLagThreshold<=0 时表示不启用同步延迟过滤。
func NewClusterState(syncLagThreshold int64) *ClusterState {
	return &ClusterState{
		nodes:            make(map[string]*NodeState),
		syncLagThreshold: syncLagThreshold,
	}
}

// AddNode 注册（或覆盖）一个节点。返回是否为新增。
func (c *ClusterState) AddNode(id, addr string, role Role) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, existed := c.nodes[id]
	c.nodes[id] = &NodeState{
		ID:     id,
		Addr:   addr,
		Role:   role,
		Health: HealthUnknown,
	}
	if role == RolePrimary || !existed {
		c.roleEpoch++
	}
	return !existed
}

// RemoveNode 从集群中移除一个节点。返回是否确实移除。
func (c *ClusterState) RemoveNode(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.nodes[id]; !ok {
		return false
	}
	delete(c.nodes, id)
	c.roleEpoch++
	return true
}

// SetRole 设置节点角色并自增角色版本号。节点不存在时返回 false。
func (c *ClusterState) SetRole(id string, role Role) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.nodes[id]
	if !ok {
		return false
	}
	if n.Role != role {
		n.Role = role
		c.roleEpoch++
	}
	return true
}

// SetHealth 更新节点健康状态。节点不存在时返回 false。
func (c *ClusterState) SetHealth(id string, h Health) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.nodes[id]
	if !ok {
		return false
	}
	n.Health = h
	if h == HealthUp {
		n.LastContact = time.Now()
		n.failures = 0
	}
	return true
}

// SetApplied 更新节点的数据同步进度（已应用的最大 opTime）。节点不存在返回 false。
func (c *ClusterState) SetApplied(id string, appliedOp int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.nodes[id]
	if !ok {
		return false
	}
	if appliedOp > n.AppliedOp {
		n.AppliedOp = appliedOp
	}
	return true
}

// RecordProbe 记录一次探活结果并按阈值维护健康状态。
//
//   - ok=true：清零失败计数，标记 HealthUp，刷新最近联系时间；
//   - ok=false：失败计数 +1，达到 failThreshold 时标记 HealthDown。
//
// 返回该次调用后的最新健康状态；节点不存在时返回 (HealthUnknown, false)。
func (c *ClusterState) RecordProbe(id string, ok bool, failThreshold int) (Health, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, exists := c.nodes[id]
	if !exists {
		return HealthUnknown, false
	}
	if ok {
		n.failures = 0
		n.Health = HealthUp
		n.LastContact = time.Now()
		return n.Health, true
	}
	n.failures++
	if n.failures >= failThreshold {
		n.Health = HealthDown
	}
	return n.Health, true
}

// Get 返回指定节点的状态快照。节点不存在时返回 (zero, false)。
func (c *ClusterState) Get(id string) (NodeState, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n, ok := c.nodes[id]
	if !ok {
		return NodeState{}, false
	}
	return n.Clone(), true
}

// Snapshot 返回全部节点状态的快照列表（按节点 ID 升序，结果稳定）。
func (c *ClusterState) Snapshot() []NodeState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]NodeState, 0, len(c.nodes))
	for _, n := range c.nodes {
		out = append(out, n.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Primary 返回当前的主节点快照；无主节点时返回 (zero, false)。
func (c *ClusterState) Primary() (NodeState, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, n := range c.nodes {
		if n.Role == RolePrimary {
			return n.Clone(), true
		}
	}
	return NodeState{}, false
}

// RoleEpoch 返回当前角色配置版本号。
func (c *ClusterState) RoleEpoch() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.roleEpoch
}

// HealthySecondaries 返回可参与读路由的从节点快照（按 ID 升序）：
// 角色为 secondary、健康为 Up，且（启用同步延迟过滤时）与主节点的同步落后
// 不超过阈值。
func (c *ClusterState) HealthySecondaries() []NodeState {
	c.mu.RLock()
	defer c.mu.RUnlock()

	// 计算主节点进度用于同步延迟过滤。
	var primaryOp int64
	hasPrimary := false
	for _, n := range c.nodes {
		if n.Role == RolePrimary {
			primaryOp = n.AppliedOp
			hasPrimary = true
			break
		}
	}

	var out []NodeState
	for _, n := range c.nodes {
		if n.Role != RoleSecondary || n.Health != HealthUp {
			continue
		}
		// 同步延迟过滤：落后过多的从节点不参与读，降低读到过旧数据的概率。
		if c.syncLagThreshold > 0 && hasPrimary && primaryOp-n.AppliedOp > c.syncLagThreshold {
			continue
		}
		out = append(out, n.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
