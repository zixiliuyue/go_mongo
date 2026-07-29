// Package raft 实现一个简化版 Raft 分布式共识协议，为 godb 提供跨节点选主与
// 多数派仲裁能力。
//
// 覆盖 Raft 的两大核心机制：
//   - 领导人选举（Leader Election）：通过任期（term）、选举超时与 RequestVote RPC，
//     在多节点集群中自动选出唯一的主节点（leader）；leader 通过周期性心跳
//     （空的 AppendEntries）维持权威，抑制其他节点发起新选举。
//   - 日志复制与多数派提交（Log Replication）：leader 接收客户端提案（Propose），
//     经 AppendEntries 复制到多数派节点后推进提交点（commitIndex），保证一致性。
//
// 安全性与活性保障（对齐 Raft 论文的关键不变量，简化实现）：
//   - 选举安全：每个任期内每个节点最多投一票，且只投给日志“不比自己旧”的候选人，
//     从而每任期至多产生一个 leader；
//   - 多数派仲裁：当选与提交都要求获得集群多数派（N/2+1）确认，保证任意两个多数派
//     必然相交，避免脑裂与数据分歧；
//   - 网络分区容错：少数派分区因无法凑齐多数派选票而选不出 leader（不可写），
//     多数派分区可正常选主并服务，分区恢复后高任期使旧 leader 自动降级。
//
// 本文件定义协议的消息类型、节点角色与网络传输抽象。传输层通过接口抽象，
// 既可用内存传输做确定性测试（模拟分区/丢包/故障），也可替换为真实网络实现。
package raft

import "sync"

// Role 表示节点在某一时刻的 Raft 角色。
type Role int32

const (
	// Follower 跟随者：被动接收 leader 的心跳与日志，选举超时后转为候选人。
	Follower Role = iota
	// Candidate 候选人：发起选举、向其他节点拉票，获多数派票后成为 leader。
	Candidate
	// Leader 领导人：集群唯一的写入入口，周期性发心跳并复制日志。
	Leader
)

// String 返回角色的可读名称。
func (r Role) String() string {
	switch r {
	case Follower:
		return "follower"
	case Candidate:
		return "candidate"
	case Leader:
		return "leader"
	default:
		return "unknown"
	}
}

// LogEntry 是复制日志中的一条记录。
type LogEntry struct {
	Term    uint64 // 该日志被创建时所属的任期，用于日志匹配与冲突检测
	Command []byte // 应用层命令的不透明字节（本层不解释其内容）
}

// RequestVoteArgs 是 RequestVote RPC 的请求参数（候选人拉票）。
type RequestVoteArgs struct {
	Term         uint64 // 候选人的当前任期
	CandidateID  string // 候选人节点 ID
	LastLogIndex int    // 候选人最后一条日志的索引（用于日志新旧比较）
	LastLogTerm  uint64 // 候选人最后一条日志的任期
}

// RequestVoteReply 是 RequestVote RPC 的响应。
type RequestVoteReply struct {
	Term        uint64 // 应答者的当前任期，供候选人发现更高任期后降级
	VoteGranted bool   // 是否投票给该候选人
}

// AppendEntriesArgs 是 AppendEntries RPC 的请求参数（心跳 + 日志复制）。
// Entries 为空时即为纯心跳。
type AppendEntriesArgs struct {
	Term         uint64     // leader 的当前任期
	LeaderID     string     // leader 节点 ID
	PrevLogIndex int        // 新日志前一条的索引（用于一致性检查）
	PrevLogTerm  uint64     // 新日志前一条的任期
	Entries      []LogEntry // 待复制的日志条目（心跳时为空）
	LeaderCommit int        // leader 的提交点，follower 据此推进本地提交
}

// AppendEntriesReply 是 AppendEntries RPC 的响应。
type AppendEntriesReply struct {
	Term    uint64 // 应答者的当前任期，供 leader 发现更高任期后降级
	Success bool   // 一致性检查是否通过并成功追加
	// MatchIndex 是追加成功后应答者与 leader 已匹配的最高日志索引，
	// 供 leader 更新 nextIndex/matchIndex，推进多数派提交。
	MatchIndex int
}

// Transport 抽象节点间的 RPC 通信，便于替换实现与在测试中模拟网络分区/故障。
//
// 实现需保证：
//   - 目标节点不可达（分区/宕机）时返回 error，而非永久阻塞；
//   - 并发安全（可能被多个 goroutine 同时调用）。
type Transport interface {
	// SendRequestVote 向 target 节点发送 RequestVote RPC。
	SendRequestVote(target string, args *RequestVoteArgs) (*RequestVoteReply, error)
	// SendAppendEntries 向 target 节点发送 AppendEntries RPC。
	SendAppendEntries(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error)
}

// rpcHandler 是节点对外提供的 RPC 处理入口，供 Transport 把收到的请求投递给节点。
type rpcHandler interface {
	handleRequestVote(args *RequestVoteArgs) *RequestVoteReply
	handleAppendEntries(args *AppendEntriesArgs) *AppendEntriesReply
}

// MemoryNetwork 是进程内的内存网络，用于确定性地测试多节点 Raft 行为。
//
// 它维护所有节点的 RPC 处理入口，并支持“网络分区”模拟：被隔离的节点之间
// 互发 RPC 会返回错误，从而复现分区场景下的选举与仲裁行为。
type MemoryNetwork struct {
	mu       sync.RWMutex
	nodes    map[string]rpcHandler // 节点 ID -> RPC 处理入口
	isolated map[string]bool       // 被隔离（分区）的节点集合
}

// NewMemoryNetwork 创建一个空的内存网络。
func NewMemoryNetwork() *MemoryNetwork {
	return &MemoryNetwork{
		nodes:    make(map[string]rpcHandler),
		isolated: make(map[string]bool),
	}
}

// register 登记一个节点的 RPC 处理入口。
func (n *MemoryNetwork) register(id string, h rpcHandler) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.nodes[id] = h
}

// Register 是 register 的导出版本，供其他包（如 engine 集成测试）把节点接入网络。
// 传入的 node 必须实现内部 RPC 处理接口（*Node 满足该接口）。
func (n *MemoryNetwork) Register(id string, node *Node) {
	n.register(id, node)
}

// TransportFor 返回绑定到指定节点的 Transport 视图（导出版本）。
func (n *MemoryNetwork) TransportFor(from string) Transport {
	return n.transportFor(from)
}

// Isolate 隔离指定节点（模拟网络分区/宕机）：此后与它相关的 RPC 都会失败。
func (n *MemoryNetwork) Isolate(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.isolated[id] = true
}

// Reconnect 解除对指定节点的隔离，恢复其网络连通性。
func (n *MemoryNetwork) Reconnect(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.isolated, id)
}

// reachable 判断从 from 到 to 是否连通：任一端被隔离即不可达。
func (n *MemoryNetwork) reachable(from, to string) (rpcHandler, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.isolated[from] || n.isolated[to] {
		return nil, false
	}
	h, ok := n.nodes[to]
	return h, ok
}

// transportFor 返回绑定到指定节点的 Transport 视图。
func (n *MemoryNetwork) transportFor(from string) Transport {
	return &memoryTransport{net: n, from: from}
}

// memoryTransport 是 MemoryNetwork 为单个节点提供的 Transport 实现。
type memoryTransport struct {
	net  *MemoryNetwork
	from string
}

// errUnreachable 表示目标节点不可达（分区或未注册）。
var errUnreachable = &transportError{msg: "目标节点不可达"}

// transportError 是传输层错误类型。
type transportError struct{ msg string }

func (e *transportError) Error() string { return e.msg }

// SendRequestVote 通过内存网络投递 RequestVote RPC。
func (t *memoryTransport) SendRequestVote(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
	h, ok := t.net.reachable(t.from, target)
	if !ok {
		return nil, errUnreachable
	}
	return h.handleRequestVote(args), nil
}

// SendAppendEntries 通过内存网络投递 AppendEntries RPC。
func (t *memoryTransport) SendAppendEntries(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
	h, ok := t.net.reachable(t.from, target)
	if !ok {
		return nil, errUnreachable
	}
	return h.handleAppendEntries(args), nil
}
