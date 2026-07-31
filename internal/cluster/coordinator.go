// Package cluster 的协调器（Coordinator）：把集群状态、角色复制、健康检查、
// 故障提升与读路由组装为一个开箱即用的高可用协调组件。
//
// Coordinator 是本包的门面（facade），典型用法：
//
//	coord := cluster.NewCoordinator(cluster.CoordinatorConfig{
//	    SelfID:        "n0",
//	    Pinger:        myPinger,          // 探活实现（TCP/RPC/HTTP）
//	    RoleTransport: myRoleTransport,   // 角色视图广播实现
//	    Strategy:      cluster.StrategyRoundRobin,
//	    Logger:        logg,
//	})
//	coord.AddNode("n0", "10.0.0.1:27017", cluster.RolePrimary)
//	coord.AddNode("n1", "10.0.0.2:27017", cluster.RoleSecondary)
//	coord.Start()          // 启动周期健康检查 + 自动故障提升
//	defer coord.Stop()
//	target, ok := coord.RouteRead("session-42")  // 选一个从节点读
//	coord.PromoteManual("n1")                     // 手动提升
//
// 它把 HealthChecker 的 primary 下线回调接到 FailoverManager 的自动提升，并在提升
// 后通过 RoleReplicator 广播新角色视图，达成全集群一致认知——形成完整的
// “检测→提升→复制”高可用闭环。
package cluster

import (
	"log/slog"
	"time"
)

// Logger 抽象日志输出，兼容项目 internal/logger（其方法签名一致）。
// 传 nil 时使用无操作日志。
type Logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// nopLogger 是无操作日志，用于未提供 Logger 的场景。
type nopLogger struct{}

func (nopLogger) Info(string, ...any)  {}
func (nopLogger) Warn(string, ...any)  {}
func (nopLogger) Error(string, ...any) {}

// CoordinatorConfig 是协调器配置。
type CoordinatorConfig struct {
	SelfID           string                  // 本节点 ID
	Pinger           Pinger                  // 健康探活实现（必填以启用健康检查）
	RoleTransport    RoleTransport           // 角色视图广播实现（可为 nil，则不广播）
	Strategy         RouteStrategy           // 读路由策略
	HealthInterval   time.Duration           // 探活周期（<=0 用默认 1s）
	FailThreshold    int                     // 探活失败阈值（<=0 用默认 3）
	SyncLagThreshold int64                   // 从节点可读的最大同步落后（<=0 不过滤）
	PrimaryFallback  bool                    // 无健康从节点时读是否回退 primary
	Logger           Logger                  // 日志（可为 nil）
	RoleView         func(ev PromotionEvent) // 额外的提升回调（可为 nil，如驱动引擎切换）
}

// Coordinator 组合所有子模块，提供高可用角色管理的统一入口。
type Coordinator struct {
	cfg      CoordinatorConfig
	state    *ClusterState
	metrics  *Metrics
	router   *ReadRouter
	health   *HealthChecker
	failover *FailoverManager
	roleRepl *RoleReplicator
	log      Logger
}

// NewCoordinator 组装并返回一个协调器（尚未启动后台健康检查）。
func NewCoordinator(cfg CoordinatorConfig) *Coordinator {
	log := cfg.Logger
	if log == nil {
		log = nopLogger{}
	}
	state := NewClusterState(cfg.SyncLagThreshold)
	metrics := NewMetrics()
	router := NewReadRouter(state, cfg.Strategy,
		WithPrimaryFallback(cfg.PrimaryFallback),
		WithMetrics(metrics),
	)
	failover := NewFailoverManager(state, metrics)
	c := &Coordinator{
		cfg:      cfg,
		state:    state,
		metrics:  metrics,
		router:   router,
		failover: failover,
		log:      log,
	}
	if cfg.RoleTransport != nil {
		c.roleRepl = NewRoleReplicator(state, cfg.RoleTransport, cfg.SelfID)
	}
	if cfg.Pinger != nil {
		c.health = NewHealthChecker(state, cfg.Pinger, HealthCheckerConfig{
			Interval:      cfg.HealthInterval,
			FailThreshold: cfg.FailThreshold,
		}, metrics)
		// 健康检查检测到 primary 下线 → 自动提升。
		c.health.OnPrimaryDown(c.onPrimaryDown)
	}
	// 提升后：记录日志、广播角色视图、触发用户回调。
	failover.SetHook(c.afterPromotion)
	return c
}

// AddNode 注册一个集群节点。
func (c *Coordinator) AddNode(id, addr string, role Role) {
	c.state.AddNode(id, addr, role)
}

// RemoveNode 移除一个集群节点。
func (c *Coordinator) RemoveNode(id string) { c.state.RemoveNode(id) }

// UpdateApplied 更新某节点的数据同步进度（供复制层上报）。
func (c *Coordinator) UpdateApplied(id string, appliedOp int64) { c.state.SetApplied(id, appliedOp) }

// RouteRead 选择一个读目标节点。routeKey 仅在一致性哈希策略下使用。
func (c *Coordinator) RouteRead(routeKey string) (NodeState, bool) {
	return c.router.Route(routeKey)
}

// PromoteManual 手动将目标节点提升为 primary。
func (c *Coordinator) PromoteManual(targetID string) (PromotionEvent, error) {
	c.log.Info("手动故障提升触发", "target", targetID)
	return c.failover.PromoteManual(targetID)
}

// State 返回集群状态管理器（供查询快照/指标）。
func (c *Coordinator) State() *ClusterState { return c.state }

// Metrics 返回指标收集器。
func (c *Coordinator) Metrics() *Metrics { return c.metrics }

// CheckOnce 手动触发一轮健康检查（未启用 Pinger 时为无操作，返回 0）。
func (c *Coordinator) CheckOnce() int {
	if c.health == nil {
		return 0
	}
	return c.health.CheckOnce()
}

// Start 启动后台周期健康检查（未配置 Pinger 时为无操作）。
func (c *Coordinator) Start() {
	if c.health != nil {
		c.health.Start()
		c.log.Info("集群协调器已启动", "self", c.cfg.SelfID)
	}
}

// Stop 停止后台健康检查。
func (c *Coordinator) Stop() {
	if c.health != nil {
		c.health.Stop()
	}
}

// onPrimaryDown 是 primary 下线时的自动提升处理。
func (c *Coordinator) onPrimaryDown(primaryID string) {
	c.log.Warn("检测到主节点下线，触发自动故障提升", "old_primary", primaryID)
	ev, err := c.failover.PromoteAuto(primaryID)
	if err != nil {
		c.log.Error("自动故障提升失败", "old_primary", primaryID, "err", err.Error())
		return
	}
	c.log.Info("自动故障提升完成",
		"old_primary", ev.OldPrimary, "new_primary", ev.NewPrimary,
		"latency_ms", ev.Latency.Milliseconds(), "epoch", ev.Epoch)
}

// afterPromotion 是任意提升（自动/手动）完成后的统一处理：日志 + 角色视图广播 + 用户回调。
func (c *Coordinator) afterPromotion(ev PromotionEvent) {
	c.log.Info("角色切换完成",
		slogKV("old_primary", ev.OldPrimary), slogKV("new_primary", ev.NewPrimary),
		slogKV("automatic", ev.Automatic), slogKV("epoch", ev.Epoch),
		slogKV("latency_us", ev.Latency.Microseconds()))
	// 广播新角色视图，使全集群达成一致认知。
	if c.roleRepl != nil {
		sent := c.roleRepl.Broadcast()
		c.log.Info("角色视图已广播", "sent", sent, "epoch", ev.Epoch)
	}
	// 触发用户回调（如驱动本地引擎 Promote/Demote）。
	if c.cfg.RoleView != nil {
		c.cfg.RoleView(ev)
	}
}

// slogKV 构造一个 slog 属性键值对，便于结构化日志（与 internal/logger 的可变参数兼容）。
func slogKV(key string, val any) any { return slog.Any(key, val) }
