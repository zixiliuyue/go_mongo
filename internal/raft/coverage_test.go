// Package raft 的补充覆盖测试：针对纯函数、只读访问器、生命周期与错误分支，
// 补齐单元测试以达成 100% 语句覆盖。
//
// 测试设计原则：
//   - 纯函数（max/min）直接断言输入输出；
//   - 只读访问器（Role/LeaderID/Term/IsLeader/CommitIndex）验证读值正确；
//   - 生命周期（Stop 幂等、setRole 早退与回调）覆盖分支；
//   - 通过可编程的桩传输（stubTransport）确定性地触发选举/心跳中的错误与降级分支；
//   - 通过原始 TCP 连接触发 TCPTransport 的异常处理路径。
package raft

import (
	"testing"
	"time"
)

// stubTransport 是可编程的 Transport 桩，用于确定性触发节点内部分支。
type stubTransport struct {
	voteFn   func(target string, args *RequestVoteArgs) (*RequestVoteReply, error)
	appendFn func(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error)
}

func (s *stubTransport) SendRequestVote(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
	return s.voteFn(target, args)
}

func (s *stubTransport) SendAppendEntries(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
	return s.appendFn(target, args)
}

// TestMaxMin 覆盖纯函数 max/min 的两个分支。
func TestMaxMin(t *testing.T) {
	if max(3, 5) != 5 || max(5, 3) != 5 || max(4, 4) != 4 {
		t.Fatal("max 结果错误")
	}
	if min(3, 5) != 3 || min(5, 3) != 3 || min(4, 4) != 4 {
		t.Fatal("min 结果错误")
	}
}

// TestReadAccessors 覆盖只读访问器 Role/LeaderID/Term/IsLeader/CommitIndex。
func TestReadAccessors(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	if n.Role() != Follower {
		t.Fatal("初始角色应为 follower")
	}
	if n.LeaderID() != "" {
		t.Fatal("初始 leaderID 应为空")
	}
	if n.Term() != 0 || n.IsLeader() || n.CommitIndex() != 0 {
		t.Fatal("初始状态访问器异常")
	}
	// 修改内部状态后再读，验证访问器读到最新值。
	n.mu.Lock()
	n.role = Leader
	n.leaderID = "n0"
	n.currentTerm = 7
	n.commitIndex = 3
	n.mu.Unlock()
	if n.Role() != Leader || n.LeaderID() != "n0" || n.Term() != 7 || !n.IsLeader() || n.CommitIndex() != 3 {
		t.Fatal("访问器未读到更新后的状态")
	}
}

// TestStopIdempotent 覆盖 Stop 的重复停止（早退）分支。
func TestStopIdempotent(t *testing.T) {
	n := newTestNode("n0", nil)
	n.Start()
	n.Stop()
	n.Stop() // 第二次应走已停止早退分支
}

// TestSetRoleBranches 覆盖 setRole 的“角色未变早退”与“触发回调”分支。
func TestSetRoleBranches(t *testing.T) {
	roleCh := make(chan Role, 4)
	n := NewNode(Config{
		ID:           "n0",
		OnRoleChange: func(role Role, term uint64) { roleCh <- role },
	})
	n.mu.Lock()
	n.setRole(Follower)  // 与当前相同 -> 早退，不回调
	n.setRole(Candidate) // 变化 -> 回调
	n.mu.Unlock()

	select {
	case r := <-roleCh:
		if r != Candidate {
			t.Fatalf("回调角色应为 candidate，实际 %s", r)
		}
	case <-time.After(time.Second):
		t.Fatal("角色变化应触发回调")
	}
	// 确认“未变化”不会产生额外回调。
	select {
	case r := <-roleCh:
		t.Fatalf("角色未变化不应回调，却收到 %s", r)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestMemoryNetworkExportedHelpers 覆盖 Register/TransportFor 与 transportError.Error。
func TestMemoryNetworkExportedHelpers(t *testing.T) {
	net := NewMemoryNetwork()
	n := newTestNode("n0", nil)
	net.Register("n0", n)
	tr := net.TransportFor("n0")
	if tr == nil {
		t.Fatal("TransportFor 应返回传输实例")
	}
	// 覆盖 transportError.Error()。
	if errUnreachable.Error() == "" {
		t.Fatal("transportError.Error 应返回非空信息")
	}
}

// TestWaitCommitTimeout 覆盖 WaitCommit 的超时（返回 false）分支。
func TestWaitCommitTimeout(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	// commitIndex 恒为 0，等待索引 5 必然超时。
	if n.WaitCommit(5, 80*time.Millisecond) {
		t.Fatal("未提交时 WaitCommit 应超时返回 false")
	}
	// 已满足条件时应立即返回 true。
	n.mu.Lock()
	n.commitIndex = 5
	n.mu.Unlock()
	if !n.WaitCommit(5, time.Second) {
		t.Fatal("已提交时 WaitCommit 应返回 true")
	}
}

// TestApplyPendingWithApplyFunc 覆盖 applyPending 的 apply!=nil 分支。
func TestApplyPendingWithApplyFunc(t *testing.T) {
	applied := make(chan int, 4)
	n := NewNode(Config{
		ID:        "n0",
		ApplyFunc: func(entry LogEntry, index int) { applied <- index },
	})
	n.mu.Lock()
	n.log = append(n.log, LogEntry{Term: 1, Command: []byte("a")})
	n.log = append(n.log, LogEntry{Term: 1, Command: []byte("b")})
	n.commitIndex = 2
	n.applyPending()
	n.mu.Unlock()

	// 应回调两次（索引 1、2）。
	for i := 0; i < 2; i++ {
		select {
		case <-applied:
		case <-time.After(time.Second):
			t.Fatal("applyPending 应回调 apply 函数")
		}
	}
}

// TestStartElectionDiscoverHigherTerm 覆盖 startElection 中“投票响应含更高任期→降级”分支。
func TestStartElectionDiscoverHigherTerm(t *testing.T) {
	stub := &stubTransport{
		voteFn: func(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
			// 返回更高任期，迫使候选人降级。
			return &RequestVoteReply{Term: 999, VoteGranted: false}, nil
		},
		appendFn: func(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
			return &AppendEntriesReply{Term: 999}, nil
		},
	}
	n := NewNode(Config{
		ID: "n0", Peers: []string{"n1", "n2"}, Transport: stub,
		ElectionTimeoutMin: 40 * time.Millisecond,
	})
	n.Start()
	defer n.Stop()

	// 选举发起后收到更高任期，应降级为 follower 且任期升到 999。
	if !waitFor(2*time.Second, func() bool { return n.Term() >= 999 && n.Role() == Follower }) {
		t.Fatalf("收到更高任期应降级：term=%d role=%s", n.Term(), n.Role())
	}
}

// TestBroadcastHeartbeatBranches 覆盖 broadcastHeartbeat 的失败回退与更高任期降级分支。
func TestBroadcastHeartbeatBranches(t *testing.T) {
	// 场景一：follower 返回 Success=false，触发 nextIndex 回退。
	failStub := &stubTransport{
		appendFn: func(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
			return &AppendEntriesReply{Term: args.Term, Success: false}, nil
		},
		voteFn: func(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
			return &RequestVoteReply{Term: args.Term, VoteGranted: false}, nil
		},
	}
	n := NewNode(Config{ID: "n0", Peers: []string{"n1"}, Transport: failStub})
	n.mu.Lock()
	n.role = Leader
	n.currentTerm = 2
	n.leaderID = "n0"
	n.log = append(n.log, LogEntry{Term: 2, Command: []byte("x")})
	n.nextIndex["n1"] = 2
	n.matchIndex["n1"] = 0
	n.mu.Unlock()
	n.broadcastHeartbeat()
	// nextIndex 应被回退（从 2 减到 1）。
	if !waitFor(time.Second, func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.nextIndex["n1"] == 1
	}) {
		t.Fatal("Success=false 应触发 nextIndex 回退")
	}

	// 场景二：follower 返回更高任期，触发 leader 降级。
	higherStub := &stubTransport{
		appendFn: func(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
			return &AppendEntriesReply{Term: 500, Success: false}, nil
		},
		voteFn: func(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
			return &RequestVoteReply{Term: 500}, nil
		},
	}
	n2 := NewNode(Config{ID: "n0", Peers: []string{"n1"}, Transport: higherStub})
	n2.mu.Lock()
	n2.role = Leader
	n2.currentTerm = 2
	n2.nextIndex["n1"] = 1
	n2.mu.Unlock()
	n2.broadcastHeartbeat()
	if !waitFor(time.Second, func() bool { return n2.Term() == 500 && n2.Role() == Follower }) {
		t.Fatalf("更高任期应使 leader 降级：term=%d role=%s", n2.Term(), n2.Role())
	}
}

// TestBroadcastHeartbeatSuccessAdvances 覆盖 broadcastHeartbeat 的成功分支（matchIndex 更新 + 提交推进）。
func TestBroadcastHeartbeatSuccessAdvances(t *testing.T) {
	okStub := &stubTransport{
		appendFn: func(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
			// 汇报已复制到与 leader 一致的索引。
			return &AppendEntriesReply{Term: args.Term, Success: true, MatchIndex: 1}, nil
		},
		voteFn: func(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
			return &RequestVoteReply{Term: args.Term, VoteGranted: true}, nil
		},
	}
	// 两节点集群（peers=1），多数派=2，需要自身 + 1 个 peer。
	n := NewNode(Config{ID: "n0", Peers: []string{"n1"}, Transport: okStub})
	n.mu.Lock()
	n.role = Leader
	n.currentTerm = 2
	n.log = append(n.log, LogEntry{Term: 2, Command: []byte("x")})
	n.nextIndex["n1"] = 1
	n.matchIndex["n1"] = 0
	n.mu.Unlock()
	n.broadcastHeartbeat()
	if !waitFor(time.Second, func() bool { return n.CommitIndex() == 1 }) {
		t.Fatalf("多数派复制成功应推进 commitIndex，实际 %d", n.CommitIndex())
	}
}

// TestHeartbeatLoopExitsOnRoleChange 覆盖 heartbeatLoop 因角色不再是 leader 而退出的分支。
func TestHeartbeatLoopExitsOnRoleChange(t *testing.T) {
	stub := &stubTransport{
		appendFn: func(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
			return &AppendEntriesReply{Term: args.Term, Success: true, MatchIndex: 0}, nil
		},
		voteFn: func(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
			return &RequestVoteReply{Term: args.Term, VoteGranted: true}, nil
		},
	}
	n := NewNode(Config{ID: "n0", Peers: []string{"n1"}, Transport: stub, HeartbeatInterval: 15 * time.Millisecond})
	n.mu.Lock()
	n.currentTerm = 1
	n.wg.Add(1)
	n.mu.Unlock()
	go n.heartbeatLoop() // 手动启动，但角色为 follower
	// 因为不是 leader，心跳循环应在下一 tick 退出。
	time.Sleep(60 * time.Millisecond)
	n.Stop()
}

// TestHandleAppendEntriesPrevIndexOutOfRange 覆盖 PrevLogIndex 越界的拒绝分支。
func TestHandleAppendEntriesPrevIndexOutOfRange(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	n.currentTerm = 1
	reply := n.handleAppendEntries(&AppendEntriesArgs{
		Term: 1, LeaderID: "n1", PrevLogIndex: 99, PrevLogTerm: 1,
	})
	if reply.Success {
		t.Fatal("PrevLogIndex 越界应拒绝")
	}
}

// TestHandleAppendEntriesLowerTerm 覆盖 leader 任期更低被拒绝的分支。
func TestHandleAppendEntriesLowerTerm(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	n.currentTerm = 5
	reply := n.handleAppendEntries(&AppendEntriesArgs{Term: 3, LeaderID: "n1"})
	if reply.Success || reply.Term != 5 {
		t.Fatalf("低任期 leader 应被拒绝: %+v", reply)
	}
}
