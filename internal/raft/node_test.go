// Package raft 的 RPC 处理单元测试（确定性，不依赖计时）。
//
// 直接调用 handleRequestVote / handleAppendEntries，验证 Raft 论文规定的关键规则：
// 任期比较、每任期一票、日志新旧比较、一致性检查、日志覆盖与提交推进。
package raft

import "testing"

// newTestNode 创建一个不启动后台循环的单节点，供纯 RPC 逻辑测试。
func newTestNode(id string, peers []string) *Node {
	return NewNode(Config{ID: id, Peers: peers, Transport: nil})
}

// TestRequestVoteGrantsWhenEligible 验证首次收到合格候选人请求时投票。
func TestRequestVoteGrantsWhenEligible(t *testing.T) {
	n := newTestNode("n0", []string{"n1", "n2"})
	reply := n.handleRequestVote(&RequestVoteArgs{Term: 1, CandidateID: "n1", LastLogIndex: 0, LastLogTerm: 0})
	if !reply.VoteGranted {
		t.Fatal("合格候选人应获得投票")
	}
	if n.votedFor != "n1" || n.currentTerm != 1 {
		t.Fatalf("投票后状态异常: votedFor=%s term=%d", n.votedFor, n.currentTerm)
	}
}

// TestRequestVoteRejectsLowerTerm 验证拒绝任期更低的候选人。
func TestRequestVoteRejectsLowerTerm(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	n.currentTerm = 5
	reply := n.handleRequestVote(&RequestVoteArgs{Term: 3, CandidateID: "n1"})
	if reply.VoteGranted {
		t.Fatal("低任期候选人不应获得投票")
	}
	if reply.Term != 5 {
		t.Fatalf("应返回本节点任期 5，实际 %d", reply.Term)
	}
}

// TestRequestVoteOnePerTerm 验证同一任期内最多投一票。
func TestRequestVoteOnePerTerm(t *testing.T) {
	n := newTestNode("n0", []string{"n1", "n2"})
	// 先投给 n1。
	if r := n.handleRequestVote(&RequestVoteArgs{Term: 1, CandidateID: "n1"}); !r.VoteGranted {
		t.Fatal("首票应投给 n1")
	}
	// 同任期 n2 来拉票应被拒绝。
	if r := n.handleRequestVote(&RequestVoteArgs{Term: 1, CandidateID: "n2"}); r.VoteGranted {
		t.Fatal("同任期不应再投给 n2")
	}
}

// TestRequestVoteRejectsStaleLog 验证拒绝日志比自己旧的候选人。
func TestRequestVoteRejectsStaleLog(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	// 本节点有更新的日志（term=2）。
	n.currentTerm = 2
	n.log = append(n.log, LogEntry{Term: 2, Command: []byte("x")})
	// 候选人日志较旧（LastLogTerm=1）。
	reply := n.handleRequestVote(&RequestVoteArgs{Term: 3, CandidateID: "n1", LastLogIndex: 1, LastLogTerm: 1})
	if reply.VoteGranted {
		t.Fatal("日志更旧的候选人不应获得投票")
	}
}

// TestAppendEntriesHeartbeatResetsAndFollows 验证心跳使节点跟随 leader 并重置状态。
func TestAppendEntriesHeartbeatResetsAndFollows(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	n.currentTerm = 1
	n.role = Candidate // 假设正在选举
	reply := n.handleAppendEntries(&AppendEntriesArgs{Term: 2, LeaderID: "n1", PrevLogIndex: 0, PrevLogTerm: 0})
	if !reply.Success {
		t.Fatal("合法心跳应成功")
	}
	if n.role != Follower || n.leaderID != "n1" || n.currentTerm != 2 {
		t.Fatalf("收到更高任期心跳后应跟随 leader: role=%s leader=%s term=%d", n.role, n.leaderID, n.currentTerm)
	}
}

// TestAppendEntriesReplicatesLog 验证日志复制与提交推进。
func TestAppendEntriesReplicatesLog(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	// leader 发来两条日志，PrevLogIndex=0（从头开始）。
	args := &AppendEntriesArgs{
		Term: 1, LeaderID: "n1", PrevLogIndex: 0, PrevLogTerm: 0,
		Entries:      []LogEntry{{Term: 1, Command: []byte("a")}, {Term: 1, Command: []byte("b")}},
		LeaderCommit: 2,
	}
	reply := n.handleAppendEntries(args)
	if !reply.Success || reply.MatchIndex != 2 {
		t.Fatalf("日志复制应成功且 MatchIndex=2，实际 success=%v idx=%d", reply.Success, reply.MatchIndex)
	}
	if len(n.log) != 3 { // 哨兵 + 2 条
		t.Fatalf("应有 3 条日志（含哨兵），实际 %d", len(n.log))
	}
	if n.commitIndex != 2 {
		t.Fatalf("commitIndex 应推进到 2，实际 %d", n.commitIndex)
	}
}

// TestAppendEntriesConsistencyCheckFails 验证 PrevLog 不匹配时拒绝并截断。
func TestAppendEntriesConsistencyCheckFails(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	n.currentTerm = 2
	n.log = append(n.log, LogEntry{Term: 1, Command: []byte("old")})
	// leader 声称 PrevLogIndex=1 处任期为 2，但本地是 1：冲突。
	reply := n.handleAppendEntries(&AppendEntriesArgs{Term: 2, LeaderID: "n1", PrevLogIndex: 1, PrevLogTerm: 2})
	if reply.Success {
		t.Fatal("一致性检查失败应返回 success=false")
	}
}

// TestAppendEntriesOverwritesConflict 验证冲突日志被覆盖。
func TestAppendEntriesOverwritesConflict(t *testing.T) {
	n := newTestNode("n0", []string{"n1"})
	n.currentTerm = 2
	// 本地已有一条 term=1 的日志（索引 1）。
	n.log = append(n.log, LogEntry{Term: 1, Command: []byte("old")})
	// leader 从索引 1 覆盖为 term=2 的新日志。
	args := &AppendEntriesArgs{
		Term: 2, LeaderID: "n1", PrevLogIndex: 0, PrevLogTerm: 0,
		Entries: []LogEntry{{Term: 2, Command: []byte("new")}},
	}
	reply := n.handleAppendEntries(args)
	if !reply.Success {
		t.Fatal("覆盖冲突日志应成功")
	}
	if string(n.log[1].Command) != "new" || n.log[1].Term != 2 {
		t.Fatalf("索引 1 应被覆盖为 new(term=2)，实际 %+v", n.log[1])
	}
}

// TestMajorityCalc 验证多数派计算。
func TestMajorityCalc(t *testing.T) {
	cases := []struct {
		peers int
		want  int
	}{
		{peers: 0, want: 1}, // 单节点
		{peers: 2, want: 2}, // 3 节点
		{peers: 4, want: 3}, // 5 节点
	}
	for _, tc := range cases {
		peers := make([]string, tc.peers)
		n := newTestNode("n0", peers)
		if got := n.majority(); got != tc.want {
			t.Errorf("%d 节点集群多数派应为 %d，实际 %d", tc.peers+1, tc.want, got)
		}
	}
}

// TestRoleString 覆盖角色字符串。
func TestRoleString(t *testing.T) {
	if Follower.String() != "follower" || Candidate.String() != "candidate" || Leader.String() != "leader" {
		t.Fatal("角色字符串异常")
	}
	if Role(99).String() != "unknown" {
		t.Fatal("未知角色应为 unknown")
	}
}
