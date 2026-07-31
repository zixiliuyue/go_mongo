// Package cluster 的健康检查（HealthChecker）。
//
// 目标：周期性探测各节点存活，按“连续失败阈值”判定上/下线，为自动故障提升提供依据。
//
// 关键参数（默认值满足 max_downtime < 5s）：
//   - Interval：探活周期，默认 1s；
//   - FailThreshold：连续失败多少次判定为 Down，默认 3 次；
//   - 因此从故障发生到判定 Down 最长约 Interval * FailThreshold ≈ 3s，
//     叠加提升的亚毫秒级状态翻转，整体切换中断可控制在 5s 内。
//
// Pinger 抽象探活方式（TCP 连接、RPC ping、HTTP 健康端点等），便于替换与测试。
// 每轮探活后，若发现 primary 被判定为 Down，会触发注册的 onPrimaryDown 回调，
// 由故障提升模块（FailoverManager）接管后续自动提升。
package cluster

import (
	"sync"
	"time"
)

// Pinger 抽象对单个节点的存活探测。返回 nil 表示健康，非 nil 表示本次探测失败。
type Pinger interface {
	Ping(node NodeState) error
}

// PingerFunc 是把普通函数适配为 Pinger 的辅助类型。
type PingerFunc func(node NodeState) error

// Ping 实现 Pinger 接口。
func (f PingerFunc) Ping(node NodeState) error { return f(node) }

// HealthCheckerConfig 是健康检查配置。
type HealthCheckerConfig struct {
	Interval      time.Duration // 探活周期（<=0 用默认 1s）
	FailThreshold int           // 连续失败阈值（<=0 用默认 3）
}

// HealthChecker 周期性探活并维护集群状态中的健康标记。
type HealthChecker struct {
	state   *ClusterState
	pinger  Pinger
	metrics *Metrics
	cfg     HealthCheckerConfig

	mu            sync.Mutex
	onPrimaryDown func(primaryID string) // primary 被判定 Down 时回调（可为 nil）
	stopCh        chan struct{}
	running       bool
	wg            sync.WaitGroup
}

// NewHealthChecker 创建健康检查器。metrics 可为 nil。
func NewHealthChecker(state *ClusterState, pinger Pinger, cfg HealthCheckerConfig, metrics *Metrics) *HealthChecker {
	if cfg.Interval <= 0 {
		cfg.Interval = time.Second
	}
	if cfg.FailThreshold <= 0 {
		cfg.FailThreshold = 3
	}
	return &HealthChecker{state: state, pinger: pinger, metrics: metrics, cfg: cfg}
}

// OnPrimaryDown 注册 primary 被判定下线时的回调（供自动故障提升挂接）。
func (h *HealthChecker) OnPrimaryDown(fn func(primaryID string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onPrimaryDown = fn
}

// CheckOnce 执行一轮全量探活：对每个节点 Ping，按阈值更新健康状态。
// 返回本轮被判定为 Down 的节点数。若某个 primary 在本轮转为 Down，触发回调。
func (h *HealthChecker) CheckOnce() int {
	nodes := h.state.Snapshot()
	downCount := 0
	for _, n := range nodes {
		err := h.pinger.Ping(n)
		ok := err == nil
		if h.metrics != nil {
			h.metrics.IncProbe(ok)
		}
		newHealth, _ := h.state.RecordProbe(n.ID, ok, h.cfg.FailThreshold)
		if newHealth == HealthDown {
			downCount++
			// 若刚判定下线的是 primary，触发回调（仅在状态由非 Down 变为 Down 时）。
			if n.Role == RolePrimary && n.Health != HealthDown {
				h.firePrimaryDown(n.ID)
			}
		}
	}
	return downCount
}

// firePrimaryDown 安全地触发 primary 下线回调（在锁外调用回调，避免死锁）。
func (h *HealthChecker) firePrimaryDown(primaryID string) {
	h.mu.Lock()
	fn := h.onPrimaryDown
	h.mu.Unlock()
	if fn != nil {
		fn(primaryID)
	}
}

// Start 启动后台周期探活循环（幂等）。
func (h *HealthChecker) Start() {
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		return
	}
	h.running = true
	h.stopCh = make(chan struct{})
	stop := h.stopCh
	h.mu.Unlock()

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		ticker := time.NewTicker(h.cfg.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				h.CheckOnce()
			}
		}
	}()
}

// Stop 停止后台探活循环并等待退出（幂等）。
func (h *HealthChecker) Stop() {
	h.mu.Lock()
	if !h.running {
		h.mu.Unlock()
		return
	}
	h.running = false
	close(h.stopCh)
	h.mu.Unlock()
	h.wg.Wait()
}
