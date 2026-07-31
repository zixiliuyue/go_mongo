// Package cluster 的协调器与指标单元测试，含端到端自动故障提升与切换中断时间验证。
package cluster

import (
	"sync"
	"testing"
	"time"
)

// TestMetricsSnapshot 覆盖各指标累加与快照。
func TestMetricsSnapshot(t *testing.T) {
	m := NewMetrics()
	m.IncRoleSwitch()
	m.IncAutoPromotion()
	m.IncManualPromotion()
	m.IncProbe(true)
	m.IncProbe(false)
	m.ObserveSwitchLatency(5 * time.Millisecond)
	m.IncRoute("n1")
	m.IncRoute("n1")
	m.IncRoute("n2")

	s := m.Snapshot()
	if s.RoleSwitches != 1 || s.AutoPromotions != 1 || s.ManualPromotions != 1 {
		t.Fatalf("提升类指标异常: %+v", s)
	}
	if s.ProbeSuccess != 1 || s.ProbeFailure != 1 {
		t.Fatalf("探活指标异常: %+v", s)
	}
	if s.LastSwitch != 5*time.Millisecond {
		t.Fatalf("切换耗时异常: %v", s.LastSwitch)
	}
	if s.RouteCounts["n1"] != 2 || s.RouteCounts["n2"] != 1 {
		t.Fatalf("路由计数异常: %+v", s.RouteCounts)
	}
}

// recordingLogger 记录日志调用次数，验证日志功能被触发。
type recordingLogger struct {
	mu    sync.Mutex
	infos int
	warns int
	errs  int
}

func (l *recordingLogger) Info(string, ...any)  { l.mu.Lock(); l.infos++; l.mu.Unlock() }
func (l *recordingLogger) Warn(string, ...any)  { l.mu.Lock(); l.warns++; l.mu.Unlock() }
func (l *recordingLogger) Error(string, ...any) { l.mu.Lock(); l.errs++; l.mu.Unlock() }

// TestCoordinatorManualPromotionAndRoute 覆盖协调器手动提升 + 读路由 + 角色广播。
func TestCoordinatorManualPromotionAndRoute(t *testing.T) {
	tr := newFakeRoleTransport()
	log := &recordingLogger{}
	var hookEv PromotionEvent
	coord := NewCoordinator(CoordinatorConfig{
		SelfID:        "p",
		RoleTransport: tr,
		Strategy:      StrategyRoundRobin,
		Logger:        log,
		RoleView:      func(ev PromotionEvent) { hookEv = ev },
	})
	coord.AddNode("p", "ap", RolePrimary)
	coord.AddNode("s1", "a1", RoleSecondary)
	coord.AddNode("s2", "a2", RoleSecondary)
	coord.State().SetHealth("p", HealthUp)
	coord.State().SetHealth("s1", HealthUp)
	coord.State().SetHealth("s2", HealthUp)

	// 读路由应命中健康从节点。
	n, ok := coord.RouteRead("")
	if !ok || n.Role != RoleSecondary {
		t.Fatalf("读路由应命中从节点，实际 %+v", n)
	}

	// 手动提升 s1。
	ev, err := coord.PromoteManual("s1")
	if err != nil {
		t.Fatalf("手动提升失败: %v", err)
	}
	if ev.NewPrimary != "s1" {
		t.Fatalf("应提升 s1，实际 %s", ev.NewPrimary)
	}
	// 角色视图应被广播（s1、s2 收到；p=self 跳过）。
	if len(tr.received["s1"]) == 0 || len(tr.received["s2"]) == 0 {
		t.Fatal("提升后应广播角色视图给从节点")
	}
	// 用户回调应被触发。
	if hookEv.NewPrimary != "s1" {
		t.Fatal("用户 RoleView 回调应被触发")
	}
	// 日志应有 info 记录。
	if log.infos == 0 {
		t.Fatal("应产生日志记录")
	}
}

// TestCoordinatorAutoFailoverDowntime 端到端验证自动故障提升，并测量切换中断时间。
//
// 验收：从 primary 故障发生到新 primary 就绪的中断时间应满足 max_downtime < 5s。
// 这里用较短探活周期（50ms）+ 阈值 3 加速测试；真实默认 1s*3≈3s 亦在 5s 内。
func TestCoordinatorAutoFailoverDowntime(t *testing.T) {
	pinger := newScriptedPinger()
	coord := NewCoordinator(CoordinatorConfig{
		SelfID:         "p",
		Pinger:         pinger,
		Strategy:       StrategyRoundRobin,
		HealthInterval: 50 * time.Millisecond,
		FailThreshold:  3,
	})
	coord.AddNode("p", "ap", RolePrimary)
	coord.AddNode("s1", "a1", RoleSecondary)
	coord.AddNode("s2", "a2", RoleSecondary)
	// 初始全部健康。
	coord.State().SetHealth("p", HealthUp)
	coord.State().SetHealth("s1", HealthUp)
	coord.State().SetHealth("s2", HealthUp)
	coord.State().SetApplied("s1", 10)
	coord.State().SetApplied("s2", 20) // s2 更新，应被选为新主

	coord.Start()
	defer coord.Stop()

	// 模拟 primary 故障。
	failStart := time.Now()
	pinger.setFail("p", true)

	// 等待自动提升出现新的 primary（非 p）。
	var newPrimary string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p, ok := coord.State().Primary(); ok && p.ID != "p" {
			newPrimary = p.ID
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	downtime := time.Since(failStart)

	if newPrimary == "" {
		t.Fatal("自动故障提升未在超时内产生新 primary")
	}
	if newPrimary != "s2" {
		t.Fatalf("应提升同步最新的 s2，实际 %s", newPrimary)
	}
	// 验证切换中断时间满足 max_downtime < 5s。
	if downtime >= 5*time.Second {
		t.Fatalf("切换中断时间 %v 超过 5s 上限", downtime)
	}
	// 指标应记录自动提升与切换耗时。
	snap := coord.Metrics().Snapshot()
	if snap.AutoPromotions < 1 || snap.RoleSwitches < 1 {
		t.Fatalf("应记录自动提升指标: %+v", snap)
	}
}

// TestCoordinatorNoPingerNoop 覆盖未配置 Pinger 时 Start/Stop/CheckOnce 为无操作。
func TestCoordinatorNoPingerNoop(t *testing.T) {
	coord := NewCoordinator(CoordinatorConfig{SelfID: "p", Strategy: StrategyRandom})
	coord.AddNode("p", "ap", RolePrimary)
	coord.Start() // 无 Pinger，不应 panic
	if coord.CheckOnce() != 0 {
		t.Fatal("无 Pinger 时 CheckOnce 应返回 0")
	}
	coord.Stop()
}

// TestCoordinatorUpdateAppliedAndRemove 覆盖同步进度上报与节点移除。
func TestCoordinatorUpdateAppliedAndRemove(t *testing.T) {
	coord := NewCoordinator(CoordinatorConfig{SelfID: "p", Strategy: StrategyRoundRobin})
	coord.AddNode("s1", "a1", RoleSecondary)
	coord.UpdateApplied("s1", 42)
	if n, _ := coord.State().Get("s1"); n.AppliedOp != 42 {
		t.Fatal("UpdateApplied 应更新同步进度")
	}
	coord.RemoveNode("s1")
	if _, ok := coord.State().Get("s1"); ok {
		t.Fatal("RemoveNode 应移除节点")
	}
}

// TestNopLogger 覆盖无操作日志的三个方法（不 panic 即可）。
func TestNopLogger(t *testing.T) {
	var l Logger = nopLogger{}
	l.Info("x", "k", "v")
	l.Warn("y")
	l.Error("z")
}

// TestCoordinatorDefaultLoggerAndHashReplicas 覆盖默认日志回退与 WithHashReplicas 正分支。
func TestCoordinatorDefaultLoggerAndHashReplicas(t *testing.T) {
	// 不传 Logger：应回退 nopLogger，Start/手动提升不 panic。
	coord := NewCoordinator(CoordinatorConfig{SelfID: "p", Strategy: StrategyConsistentHash})
	coord.AddNode("p", "ap", RolePrimary)
	coord.AddNode("s1", "a1", RoleSecondary)
	coord.State().SetHealth("s1", HealthUp)
	if _, err := coord.PromoteManual("s1"); err != nil {
		t.Fatalf("无日志器时手动提升应成功: %v", err)
	}

	// WithHashReplicas 正值分支。
	c := setupRouterState(2)
	r := NewReadRouter(c, StrategyConsistentHash, WithHashReplicas(8))
	if r.hashReplicas != 8 {
		t.Fatalf("WithHashReplicas 应生效，实际 %d", r.hashReplicas)
	}
}

// TestCoordinatorAutoPromoteNoCandidateLogsError 覆盖自动提升无候选时的错误日志分支。
func TestCoordinatorAutoPromoteNoCandidateLogsError(t *testing.T) {
	log := &recordingLogger{}
	coord := NewCoordinator(CoordinatorConfig{SelfID: "p", Strategy: StrategyRoundRobin, Logger: log})
	coord.AddNode("p", "ap", RolePrimary)
	coord.State().SetHealth("p", HealthUp)
	// 无健康从节点：onPrimaryDown 触发自动提升应失败并记录错误日志。
	coord.onPrimaryDown("p")
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.errs == 0 {
		t.Fatal("自动提升失败应记录错误日志")
	}
}

// TestCoordinatorCheckOnceWithPinger 覆盖协调器 CheckOnce 走健康检查分支。
func TestCoordinatorCheckOnceWithPinger(t *testing.T) {
	pinger := newScriptedPinger()
	pinger.setFail("s", true)
	coord := NewCoordinator(CoordinatorConfig{
		SelfID: "p", Pinger: pinger, Strategy: StrategyRoundRobin, FailThreshold: 1,
	})
	coord.AddNode("s", "as", RoleSecondary)
	if coord.CheckOnce() < 1 {
		t.Fatal("CheckOnce 应检测到下线节点")
	}
}
