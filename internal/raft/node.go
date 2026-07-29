// Package raft 的节点核心实现：领导人选举与多数派日志复制。
//
// 每个 Node 是集群中的一个参与者，内部维护 Raft 持久状态（currentTerm/votedFor/log）
// 与易失状态（commitIndex/角色/leader 视图），并由三条后台循环驱动：
//   - 选举计时器：follower/candidate 在选举超时内未收到有效心跳则发起新选举；
//   - 心跳循环：leader 周期性向所有 peer 发送 AppendEntries（心跳 + 日志复制）；
//   - 提交推进：leader 依据多数派 matchIndex 推进 commitIndex，并回调应用层。
//
// 线程模型：Node 内部状态由单一互斥锁 mu 保护；发送 RPC 时释放锁以避免死锁，
// 收到响应后重新加锁并校验任期（防止陈旧响应污染新任期状态）。
package raft

import (
	"math/rand"
	"sync"
	"time"
)

// Config 是创建 Raft 节点的配置。
type Config struct {
	ID        string    // 本节点唯一 ID
	Peers     []string  // 集群中其他节点的 ID（不含自身）
	Transport Transport // 节点间通信实现
	Storage   Storage   // 持久状态存储（nil 时为纯内存模式，重启不保留）
	// 计时参数（<=0 时使用默认值）：
	HeartbeatInterval  time.Duration // leader 心跳间隔
	ElectionTimeoutMin time.Duration // 选举超时下界（实际值在 [min, 2*min) 随机）
	// ApplyFunc 在某条日志被提交后回调，用于把命令应用到状态机（可为 nil）。
	ApplyFunc func(entry LogEntry, index int)
	// OnRoleChange 在角色发生变化时回调（可为 nil），用于对接上层（如引擎 Promote/Demote）。
	OnRoleChange func(role Role, term uint64)
}

// 默认计时参数。选举超时远大于心跳间隔，避免正常心跳期间误触发选举。
const (
	defaultHeartbeat   = 50 * time.Millisecond
	defaultElectionMin = 150 * time.Millisecond
)

// Node 是一个 Raft 节点。
type Node struct {
	mu sync.Mutex

	id        string
	peers     []string
	transport Transport
	storage   Storage
	apply     func(LogEntry, int)
	onRole    func(Role, uint64)

	heartbeatInterval  time.Duration
	electionTimeoutMin time.Duration

	// ---- Raft 持久状态（简化：本实现保存在内存，可由上层配合 oplog 落盘）----
	currentTerm uint64     // 本节点已知的最新任期（单调递增）
	votedFor    string     // 当前任期内投票给了谁（""表示尚未投票）
	log         []LogEntry // 复制日志（索引从 1 开始，log[0] 为占位哨兵）

	// ---- 易失状态 ----
	role        Role
	leaderID    string
	commitIndex int // 已知被多数派提交的最高日志索引
	lastApplied int // 已应用到状态机的最高日志索引

	// ---- leader 专用易失状态 ----
	nextIndex  map[string]int // 对每个 peer，下一条要发送的日志索引
	matchIndex map[string]int // 对每个 peer，已知已复制的最高日志索引

	lastHeartbeat time.Time     // 最近一次收到有效 leader 心跳/投票的时间
	stopCh        chan struct{} // 停止信号
	stopped       bool
	wg            sync.WaitGroup
}

// NewNode 依据配置创建并返回一个尚未启动的 Raft 节点。调用 Start 后开始参与选举。
func NewNode(cfg Config) *Node {
	hb := cfg.HeartbeatInterval
	if hb <= 0 {
		hb = defaultHeartbeat
	}
	em := cfg.ElectionTimeoutMin
	if em <= 0 {
		em = defaultElectionMin
	}
	n := &Node{
		id:                 cfg.ID,
		peers:              append([]string{}, cfg.Peers...),
		transport:          cfg.Transport,
		storage:            cfg.Storage,
		apply:              cfg.ApplyFunc,
		onRole:             cfg.OnRoleChange,
		heartbeatInterval:  hb,
		electionTimeoutMin: em,
		log:                []LogEntry{{Term: 0}}, // 索引 0 哨兵
		role:               Follower,
		nextIndex:          make(map[string]int),
		matchIndex:         make(map[string]int),
		lastHeartbeat:      time.Now(),
		stopCh:             make(chan struct{}),
	}
	// 若配置了持久存储，尝试从磁盘恢复崩溃前的持久状态（保障选举/状态机安全性）。
	if n.storage != nil {
		if state, ok, err := n.storage.Load(); err == nil && ok {
			n.currentTerm = state.CurrentTerm
			n.votedFor = state.VotedFor
			if len(state.Log) > 0 {
				n.log = state.Log
			}
		}
	}
	return n
}

// persist 将当前的 Raft 持久状态（currentTerm/votedFor/log）落盘。
// 在任何修改这三项状态之后、且仍持有 n.mu 时调用；未配置存储时为无操作。
// 落盘失败仅表示持久性降级，不改变内存状态（保持尽力而为语义）。
func (n *Node) persist() {
	if n.storage == nil {
		return
	}
	_ = n.storage.Save(PersistentState{
		CurrentTerm: n.currentTerm,
		VotedFor:    n.votedFor,
		Log:         n.log,
	})
}

// clusterSize 返回集群总节点数（peers + 自身）。
func (n *Node) clusterSize() int {
	return len(n.peers) + 1
}

// majority 返回构成多数派所需的票数（N/2 + 1）。
func (n *Node) majority() int {
	return n.clusterSize()/2 + 1
}

// Start 启动节点的后台循环（选举计时 + 心跳）。
func (n *Node) Start() {
	n.wg.Add(1)
	go n.runElectionTimer()
}

// Stop 停止节点的所有后台循环并等待退出（幂等）。
func (n *Node) Stop() {
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return
	}
	n.stopped = true
	close(n.stopCh)
	n.mu.Unlock()
	n.wg.Wait()
}

// ---- 只读快照访问器（供上层与测试查询状态）----

// Role 返回当前角色。
func (n *Node) Role() Role {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.role
}

// Term 返回当前任期。
func (n *Node) Term() uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.currentTerm
}

// IsLeader 报告本节点当前是否为 leader。
func (n *Node) IsLeader() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.role == Leader
}

// LeaderID 返回本节点当前认为的 leader ID（未知时为 ""）。
func (n *Node) LeaderID() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.leaderID
}

// CommitIndex 返回当前已提交的最高日志索引。
func (n *Node) CommitIndex() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.commitIndex
}

// lastLogIndexAndTerm 返回最后一条日志的索引与任期。调用方需持有 n.mu。
func (n *Node) lastLogIndexAndTerm() (int, uint64) {
	idx := len(n.log) - 1
	return idx, n.log[idx].Term
}

// randomElectionTimeout 返回一个随机选举超时，落在 [min, 2*min) 区间，
// 通过随机化降低多个节点同时超时导致选票分裂的概率。
func (n *Node) randomElectionTimeout() time.Duration {
	return n.electionTimeoutMin + time.Duration(rand.Int63n(int64(n.electionTimeoutMin)))
}

// setRole 切换角色并在变化时触发回调。调用方需持有 n.mu。
func (n *Node) setRole(role Role) {
	if n.role == role {
		return
	}
	n.role = role
	if n.onRole != nil {
		// 在锁内取值、锁外回调，避免回调里反向调用 Node 造成死锁。
		role, term := n.role, n.currentTerm
		go n.onRole(role, term)
	}
}
