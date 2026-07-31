// Package cluster 的故障提升（FailoverManager）。
//
// 目标：在 primary 故障时把最合适的 secondary 提升为新 primary，支持两种触发方式：
//   - 自动提升：由 HealthChecker 检测到 primary 下线后回调触发；
//   - 手动提升：运维通过 PromoteManual 指定节点提升（用于计划内维护/演练）。
//
// 候选选择（保证数据最少丢失）：在健康的 secondary 中选择 AppliedOp（已应用 oplog
// 进度）最大者提升——它拥有最新数据，作为新 primary 数据丢失最少；AppliedOp 相同
// 时按节点 ID 字典序取最小，保证结果确定、可复现。
//
// 切换过程仅涉及集群状态中的内存角色翻转（旧 primary 降级/标记下线 + 新 primary 升级），
// 并自增 roleEpoch，随后由角色复制机制广播，使全集群达成一致认知。整个切换是
// 亚毫秒级的状态操作，配合健康检查的检测延迟，总中断时间可控制在 max_downtime 内。
//
// 并发安全：所有提升操作串行化（内部互斥锁），避免并发提升产生多主。
package cluster

import (
	"errors"
	"sync"
	"time"
)

// 预定义错误。
var (
	// ErrNoCandidate 表示没有可提升的健康 secondary。
	ErrNoCandidate = errors.New("cluster: 无可提升的健康从节点")
	// ErrNotSecondary 表示手动提升的目标不是健康的 secondary。
	ErrNotSecondary = errors.New("cluster: 目标节点不是健康的从节点")
	// ErrAlreadyPrimary 表示目标已经是 primary（手动提升的幂等提示）。
	ErrAlreadyPrimary = errors.New("cluster: 目标节点已是主节点")
)

// PromotionEvent 描述一次角色提升事件（供日志/审计/回调）。
type PromotionEvent struct {
	OldPrimary string        // 旧主节点 ID（可能为空，如首次选主）
	NewPrimary string        // 新主节点 ID
	Automatic  bool          // 是否为自动提升
	Latency    time.Duration // 本次提升耗时
	Epoch      uint64        // 提升后角色版本号
}

// PromoteHook 在提升发生后被调用（可为 nil），用于触发引擎 Promote/Demote、
// 广播角色视图、记录审计日志等副作用。
type PromoteHook func(ev PromotionEvent)

// FailoverManager 负责自动与手动故障提升。
type FailoverManager struct {
	state   *ClusterState
	metrics *Metrics

	mu   sync.Mutex
	hook PromoteHook
}

// NewFailoverManager 创建故障提升管理器。metrics 可为 nil。
func NewFailoverManager(state *ClusterState, metrics *Metrics) *FailoverManager {
	return &FailoverManager{state: state, metrics: metrics}
}

// SetHook 注册提升后回调（如驱动引擎角色切换、广播角色视图）。
func (f *FailoverManager) SetHook(hook PromoteHook) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = hook
}

// PromoteAuto 执行自动故障提升：将 downPrimaryID 标记下线并降级，选出最优健康
// secondary 提升为新 primary。若无候选返回 ErrNoCandidate。
func (f *FailoverManager) PromoteAuto(downPrimaryID string) (PromotionEvent, error) {
	return f.promote(downPrimaryID, "", true)
}

// PromoteManual 执行手动提升：将 targetID 提升为新 primary（要求其为健康 secondary）。
// 目标已是 primary 返回 ErrAlreadyPrimary；非健康从节点返回 ErrNotSecondary。
func (f *FailoverManager) PromoteManual(targetID string) (PromotionEvent, error) {
	return f.promote("", targetID, false)
}

// promote 是自动/手动提升的统一实现。串行化执行以避免并发多主。
func (f *FailoverManager) promote(downPrimaryID, targetID string, automatic bool) (PromotionEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	start := time.Now()

	// 确定被提升的目标节点。
	var target NodeState
	if automatic {
		cand, ok := f.selectCandidate()
		if !ok {
			return PromotionEvent{}, ErrNoCandidate
		}
		target = cand
	} else {
		n, ok := f.state.Get(targetID)
		if !ok {
			return PromotionEvent{}, ErrNotSecondary
		}
		if n.Role == RolePrimary {
			return PromotionEvent{}, ErrAlreadyPrimary
		}
		if n.Role != RoleSecondary || n.Health != HealthUp {
			return PromotionEvent{}, ErrNotSecondary
		}
		target = n
	}

	// 找到当前 primary（用于降级）。自动提升优先用传入的 downPrimaryID。
	oldPrimary := downPrimaryID
	if oldPrimary == "" {
		if p, ok := f.state.Primary(); ok {
			oldPrimary = p.ID
		}
	}

	// 执行角色翻转：旧 primary 降级为 secondary；目标升级为 primary。
	// 顺序：先降级旧主再升级新主，避免中间态出现双主。
	if oldPrimary != "" && oldPrimary != target.ID {
		f.state.SetRole(oldPrimary, RoleSecondary)
	}
	f.state.SetRole(target.ID, RolePrimary)

	ev := PromotionEvent{
		OldPrimary: oldPrimary,
		NewPrimary: target.ID,
		Automatic:  automatic,
		Latency:    time.Since(start),
		Epoch:      f.state.RoleEpoch(),
	}

	// 更新指标。
	if f.metrics != nil {
		f.metrics.IncRoleSwitch()
		f.metrics.ObserveSwitchLatency(ev.Latency)
		if automatic {
			f.metrics.IncAutoPromotion()
		} else {
			f.metrics.IncManualPromotion()
		}
	}

	// 触发回调（在锁内触发以保证顺序；回调应快速返回，避免阻塞后续提升）。
	if f.hook != nil {
		f.hook(ev)
	}
	return ev, nil
}

// selectCandidate 在健康 secondary 中选择最优提升候选：
// AppliedOp 最大者优先（数据最新、丢失最少）；相同则取 ID 字典序最小（确定性）。
func (f *FailoverManager) selectCandidate() (NodeState, bool) {
	secs := f.state.HealthySecondaries()
	if len(secs) == 0 {
		return NodeState{}, false
	}
	best := secs[0]
	for _, n := range secs[1:] {
		if n.AppliedOp > best.AppliedOp || (n.AppliedOp == best.AppliedOp && n.ID < best.ID) {
			best = n
		}
	}
	return best, true
}
