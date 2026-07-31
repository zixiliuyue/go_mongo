// Package cluster 的从节点读路由（ReadRouter）。
//
// 目标：将读请求路由到健康且同步延迟可接受的 secondary 节点，实现读扩展与负载均衡。
// 支持三种路由策略：
//   - StrategyRoundRobin：轮询，在候选从节点间均匀分发，负载最均衡；
//   - StrategyRandom：随机，无状态、无锁竞争，适合高并发；
//   - StrategyConsistentHash：一致性哈希，按路由键（如会话 ID / 分片键）做“粘性路由”，
//     使同一键稳定落到同一节点（利于缓存命中），且节点增删时仅少量键重新映射。
//
// 候选节点来自 ClusterState.HealthySecondaries()（已过滤不健康/同步落后过多者）。
// 无可用从节点时，可按配置回退到 primary（PrimaryFallback），保证读可用性。
package cluster

import (
	"hash/crc32"
	"math/rand"
	"sort"
	"sync"
	"sync/atomic"
)

// RouteStrategy 表示读路由策略。
type RouteStrategy int

const (
	// StrategyRoundRobin 轮询负载均衡。
	StrategyRoundRobin RouteStrategy = iota
	// StrategyRandom 随机负载均衡。
	StrategyRandom
	// StrategyConsistentHash 一致性哈希（粘性路由）。
	StrategyConsistentHash
)

// ReadRouter 基于集群状态与策略选择读目标节点。线程安全。
type ReadRouter struct {
	state    *ClusterState
	strategy RouteStrategy
	metrics  *Metrics

	// primaryFallback 为 true 时，无健康从节点则回退到 primary。
	primaryFallback bool
	// hashReplicas 是一致性哈希每个真实节点的虚拟节点数（提升分布均匀度）。
	hashReplicas int

	rrCounter atomic.Uint64 // 轮询计数器
	rng       *rand.Rand
	rngMu     sync.Mutex
}

// RouterOption 配置 ReadRouter。
type RouterOption func(*ReadRouter)

// WithPrimaryFallback 设置无健康从节点时是否回退到 primary。
func WithPrimaryFallback(enabled bool) RouterOption {
	return func(r *ReadRouter) { r.primaryFallback = enabled }
}

// WithHashReplicas 设置一致性哈希的虚拟节点倍数（<=0 时用默认值 64）。
func WithHashReplicas(n int) RouterOption {
	return func(r *ReadRouter) {
		if n > 0 {
			r.hashReplicas = n
		}
	}
}

// WithMetrics 绑定指标收集器（记录路由分发计数）。
func WithMetrics(m *Metrics) RouterOption {
	return func(r *ReadRouter) { r.metrics = m }
}

// NewReadRouter 创建读路由器。
func NewReadRouter(state *ClusterState, strategy RouteStrategy, opts ...RouterOption) *ReadRouter {
	r := &ReadRouter{
		state:        state,
		strategy:     strategy,
		hashReplicas: 64,
		rng:          rand.New(rand.NewSource(1)), // 固定种子便于测试可复现；生产可注入
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Route 选择一个读目标节点。
//
//   - routeKey 仅在一致性哈希策略下使用（如会话 ID / 分片键），其它策略忽略；
//   - 无健康从节点时：若启用 primaryFallback 则返回 primary，否则返回 (zero, false)。
//
// 返回被选中的节点快照与是否成功。
func (r *ReadRouter) Route(routeKey string) (NodeState, bool) {
	candidates := r.state.HealthySecondaries()
	if len(candidates) == 0 {
		return r.fallback()
	}

	var chosen NodeState
	switch r.strategy {
	case StrategyRandom:
		r.rngMu.Lock()
		idx := r.rng.Intn(len(candidates))
		r.rngMu.Unlock()
		chosen = candidates[idx]
	case StrategyConsistentHash:
		chosen = r.pickConsistent(candidates, routeKey)
	default: // StrategyRoundRobin
		idx := int(r.rrCounter.Add(1)-1) % len(candidates)
		chosen = candidates[idx]
	}

	if r.metrics != nil {
		r.metrics.IncRoute(chosen.ID)
	}
	return chosen, true
}

// fallback 在无健康从节点时的回退逻辑。
func (r *ReadRouter) fallback() (NodeState, bool) {
	if !r.primaryFallback {
		return NodeState{}, false
	}
	p, ok := r.state.Primary()
	if !ok || p.Health == HealthDown {
		return NodeState{}, false
	}
	if r.metrics != nil {
		r.metrics.IncRoute(p.ID)
	}
	return p, true
}

// pickConsistent 用一致性哈希在候选节点中为 routeKey 选择目标节点。
//
// 实现：为每个候选节点生成 hashReplicas 个虚拟节点哈希点，构成有序哈希环；
// 对 routeKey 求哈希后，在环上顺时针找到第一个不小于它的虚拟节点，映射回真实节点。
// 这样同一 key 稳定落到同一节点；候选集变化时仅少量 key 重新映射。
func (r *ReadRouter) pickConsistent(candidates []NodeState, routeKey string) NodeState {
	// 构建哈希环（候选集通常很小，按需构建，避免陈旧环带来的一致性问题）。
	type vnode struct {
		hash uint32
		idx  int // 指向 candidates 的下标
	}
	ring := make([]vnode, 0, len(candidates)*r.hashReplicas)
	for i, n := range candidates {
		for v := 0; v < r.hashReplicas; v++ {
			h := crc32.ChecksumIEEE([]byte(n.ID + "#" + itoa(v)))
			ring = append(ring, vnode{hash: h, idx: i})
		}
	}
	sort.Slice(ring, func(a, b int) bool { return ring[a].hash < ring[b].hash })

	key := crc32.ChecksumIEEE([]byte(routeKey))
	// 二分查找第一个 hash >= key 的虚拟节点；环形回绕到第一个。
	lo, hi := 0, len(ring)
	for lo < hi {
		mid := (lo + hi) / 2
		if ring[mid].hash < key {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == len(ring) {
		lo = 0 // 回绕
	}
	return candidates[ring[lo].idx]
}

// itoa 是极简的正整数转字符串（避免引入 strconv 于热点路径的意图不大，仅为可读性）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
