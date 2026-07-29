// Package raft 的选举计时器循环与 RPC 处理（handleRequestVote / handleAppendEntries）。
//
// 选举计时器循环 runElectionTimer 是每个节点的常驻后台协程：它周期性检查距上次
// 收到有效心跳的时间，若超过当前随机选举超时则发起选举。leader 节点不触发选举。
//
// RPC 处理按 Raft 论文规范实现：
//   - RequestVote：候选人投票请求，实施“每任期最多一票”与“日志不比自己旧才投票”的约束；
//   - AppendEntries：心跳与日志复制，由 leader 发起，follower 据此更新状态并重置计时器。
package raft

import (
	"sort"
	"time"
)

// runElectionTimer 是每个节点的后台选举监控循环，在 Start 中被启动。
// 它不直接发送 RPC，而是在超时时调用 startElection 发起选举。
func (n *Node) runElectionTimer() {
	defer n.wg.Done()

	// 第一次随机化选举超时，避免刚启动时所有节点同时超时。
	timeout := n.randomElectionTimeout()
	// 细粒度检查（远小于选举超时下界），使各节点随机化的超时能真正错开，
	// 避免粗粒度 tick 把不同随机超时量化到同一时刻而反复分裂选票。
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-n.stopCh:
			return
		case <-ticker.C:
			func() {
				n.mu.Lock()
				defer n.mu.Unlock()

				if n.stopped || n.role == Leader {
					return
				}
				// 距上次心跳的时间超过当前选举超时：发起选举。
				elapsed := time.Since(n.lastHeartbeat)
				if elapsed >= timeout {
					n.startElection()
					// 选举后重新随机化超时（防反复分裂）。
					timeout = n.randomElectionTimeout()
				}
			}()
		}
	}
}

// startElection 发起选举：自增任期、投票给自己、向所有 peer 发 RequestVote RPC。
// 调用方需持有 n.mu。
func (n *Node) startElection() {
	n.currentTerm++
	n.votedFor = n.id
	n.setRole(Candidate)
	n.leaderID = ""
	// 持久化任期与投票（必须在发送 RequestVote 前落盘，防止崩溃后二次投票）。
	n.persist()
	// 重置心跳计时器，使本次选举不因超时判断被中断。
	n.lastHeartbeat = time.Now()

	lastIdx, lastTerm := n.lastLogIndexAndTerm()
	args := &RequestVoteArgs{
		Term:         n.currentTerm,
		CandidateID:  n.id,
		LastLogIndex: lastIdx,
		LastLogTerm:  lastTerm,
	}

	// 自身已投自己一票。
	votes := 1
	need := n.majority()

	// 释放锁，并行发送 RPC（避免串联阻塞）。
	n.mu.Unlock()
	for _, peer := range n.peers {
		go func(p string) {
			reply, err := n.transport.SendRequestVote(p, args)
			n.mu.Lock()
			defer n.mu.Unlock()

			if err != nil || n.stopped || n.role != Candidate || n.currentTerm != args.Term {
				return // 自身已不是候选人/任期已变化：忽略陈旧的响应
			}
			// 发现更高任期：降级为 follower。
			if reply.Term > n.currentTerm {
				n.becomeFollower(reply.Term, "")
				return
			}
			if reply.VoteGranted {
				votes++
				if votes >= need {
					n.becomeLeader()
				}
			}
		}(peer)
	}
	n.mu.Lock()
}

// becomeFollower 降级为跟随者，并更新任期与投票记录。调用方需持有 n.mu。
func (n *Node) becomeFollower(term uint64, leader string) {
	termChanged := term != n.currentTerm
	n.setRole(Follower)
	n.currentTerm = term
	n.votedFor = ""
	n.leaderID = leader
	n.lastHeartbeat = time.Now()
	// 任期变化意味着 currentTerm/votedFor 改变，需要持久化。
	if termChanged {
		n.persist()
	}
}

// becomeLeader 晋升为 leader，初始化 leader 专用状态（nextIndex/matchIndex）。
// 立即向所有 peer 发送心跳以确立权威。调用方需持有 n.mu。
func (n *Node) becomeLeader() {
	n.setRole(Leader)
	n.leaderID = n.id
	lastIdx := len(n.log) - 1
	for _, peer := range n.peers {
		n.nextIndex[peer] = lastIdx + 1
		n.matchIndex[peer] = 0
	}
	// 晋升后立即发送一轮心跳，快速确立权威，重置其他节点的选举计时器。
	go n.broadcastHeartbeat()
	// 启动心跳维护循环（仅在成为 leader 时启动一次）。
	n.wg.Add(1)
	go n.heartbeatLoop()
}

// heartbeatLoop 是 leader 专用的心跳维护循环，周期性广播 AppendEntries。
// 仅当角色仍为 leader 且任期未变时持续运行。
func (n *Node) heartbeatLoop() {
	defer n.wg.Done()
	ticker := time.NewTicker(n.heartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-n.stopCh:
			return
		case <-ticker.C:
			n.mu.Lock()
			if n.stopped || n.role != Leader {
				n.mu.Unlock()
				return
			}
			n.mu.Unlock()
			n.broadcastHeartbeat()
		}
	}
}

// broadcastHeartbeat 向所有 peer 发送 AppendEntries（心跳或日志复制）。
// 作为 leader 调用，它同时也推进 commitIndex（依据多数派 matchIndex）。
func (n *Node) broadcastHeartbeat() {
	n.mu.Lock()
	term := n.currentTerm
	leaderID := n.id
	leaderCommit := n.commitIndex
	// 对每个 peer 构造 AppendEntries 参数。
	for _, peer := range n.peers {
		peer := peer
		prevIdx := n.nextIndex[peer] - 1
		prevTerm := n.log[prevIdx].Term
		var entries []LogEntry
		if n.nextIndex[peer] <= len(n.log)-1 {
			entries = append([]LogEntry{}, n.log[n.nextIndex[peer]:]...)
		}
		args := &AppendEntriesArgs{
			Term:         term,
			LeaderID:     leaderID,
			PrevLogIndex: prevIdx,
			PrevLogTerm:  prevTerm,
			Entries:      entries,
			LeaderCommit: leaderCommit,
		}
		// 释放锁发送 RPC（避免串联阻塞）。
		n.mu.Unlock()
		go func(p string, a *AppendEntriesArgs) {
			reply, err := n.transport.SendAppendEntries(p, a)
			n.mu.Lock()
			defer n.mu.Unlock()
			if err != nil || n.stopped || n.role != Leader || n.currentTerm != a.Term {
				return
			}
			if reply.Term > n.currentTerm {
				n.becomeFollower(reply.Term, "")
				return
			}
			if reply.Success {
				// 更新 matchIndex 与 nextIndex。
				if reply.MatchIndex > n.matchIndex[p] {
					n.matchIndex[p] = reply.MatchIndex
				}
				n.nextIndex[p] = reply.MatchIndex + 1
				// 推进 commitIndex：在多数派节点上已复制的最大索引。
				n.advanceCommitIndex()
			} else {
				// 一致性检查失败：回退 nextIndex 重试。
				n.nextIndex[p] = max(1, n.nextIndex[p]-1)
			}
		}(peer, args)
		n.mu.Lock()
	}
	n.mu.Unlock()
}

// advanceCommitIndex 在 leader 上推进 commitIndex：找到满足“在多数派节点上已复制”
// 的最大索引，且该索引对应日志的任期等于当前任期（Raft 论文 5.4.1 节约束）。
// 推进后调用 applyPending。调用方需持有 n.mu。
func (n *Node) advanceCommitIndex() {
	// 收集所有节点（包括自身）的 matchIndex。
	match := make([]int, 0, n.clusterSize())
	match = append(match, len(n.log)-1) // 自身
	for _, m := range n.matchIndex {
		match = append(match, m)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(match)))
	// 多数派中位数处的 matchIndex。
	mid := match[n.majority()-1]
	if mid > n.commitIndex && n.log[mid].Term == n.currentTerm {
		n.commitIndex = mid
		n.applyPending()
	}
}

// applyPending 将 lastApplied + 1 到 commitIndex 之间的日志逐一回调 apply 函数。
// 调用方需持有 n.mu。
func (n *Node) applyPending() {
	for n.lastApplied < n.commitIndex {
		n.lastApplied++
		entry := n.log[n.lastApplied]
		if n.apply != nil {
			// 在锁内取值、锁外回调，避免回调反向调用 Node 造成死锁。
			idx := n.lastApplied
			go n.apply(entry, idx)
		}
	}
}

// max 返回两个 int 中的较大者。
func max(a, b int) int {
	if a >= b {
		return a
	}
	return b
}

// ---- RPC 处理实现 ----

// handleRequestVote 处理来自候选人的 RequestVote RPC。线程安全。
func (n *Node) handleRequestVote(args *RequestVoteArgs) *RequestVoteReply {
	n.mu.Lock()
	defer n.mu.Unlock()

	reply := &RequestVoteReply{Term: n.currentTerm}

	// 1) 候选人的任期小于本节点：拒绝。
	if args.Term < n.currentTerm {
		reply.VoteGranted = false
		return reply
	}

	// 2) 候选人的任期高于本节点：降级为 follower。
	if args.Term > n.currentTerm {
		n.becomeFollower(args.Term, "")
	}

	// 3) 每任期最多一票：仅当本节点尚未投票或已投给该候选人时才可投票。
	lastIdx, lastTerm := n.lastLogIndexAndTerm()
	alreadyVoted := n.votedFor != "" && n.votedFor != args.CandidateID
	if alreadyVoted {
		reply.VoteGranted = false
		return reply
	}

	// 4) 日志新旧比较：候选人日志必须“不比自己旧”。
	// 比较规则：先比最后一条日志的任期，任期更大的更新；任期相同则比索引。
	upToDate := args.LastLogTerm > lastTerm ||
		(args.LastLogTerm == lastTerm && args.LastLogIndex >= lastIdx)
	if !upToDate {
		reply.VoteGranted = false
		return reply
	}

	// 通过所有检查：投票。
	n.votedFor = args.CandidateID
	n.persist()                  // 落盘投票记录，防止崩溃后同任期二次投票
	n.lastHeartbeat = time.Now() // 投票重置超时，防选票分裂
	reply.VoteGranted = true
	return reply
}

// handleAppendEntries 处理来自 leader 的 AppendEntries RPC（心跳+日志复制）。线程安全。
func (n *Node) handleAppendEntries(args *AppendEntriesArgs) *AppendEntriesReply {
	n.mu.Lock()
	defer n.mu.Unlock()

	reply := &AppendEntriesReply{Term: n.currentTerm}

	// 1) 任期检查：leader 任期小于本节点，拒绝。
	if args.Term < n.currentTerm {
		reply.Success = false
		return reply
	}

	// 2) 发现更高任期或正式 leader 身份：重置心跳并跟随后续规则。
	if args.Term > n.currentTerm || n.role != Follower {
		n.becomeFollower(args.Term, args.LeaderID)
	}
	n.lastHeartbeat = time.Now()
	n.leaderID = args.LeaderID

	// 3) 一致性检查：PrevLogIndex 处的日志任期必须匹配。
	if args.PrevLogIndex >= len(n.log) {
		reply.Success = false
		return reply
	}
	if n.log[args.PrevLogIndex].Term != args.PrevLogTerm {
		// 冲突：删除该索引及之后的所有日志（Raft 论文 5.3 节）。
		n.log = n.log[:args.PrevLogIndex]
		n.persist() // 日志被截断，需持久化
		reply.Success = false
		return reply
	}

	// 4) 处理新日志条目。
	logChanged := false
	for i, entry := range args.Entries {
		idx := args.PrevLogIndex + 1 + i
		if idx < len(n.log) {
			// 索引已存在但任期冲突：覆盖。
			if n.log[idx].Term != entry.Term {
				n.log = n.log[:idx]
				n.log = append(n.log, entry)
				logChanged = true
			}
		} else if idx == len(n.log) {
			n.log = append(n.log, entry)
			logChanged = true
		}
		// 若 idx > len(n.log)，则存在间隙，由上层一致性检查重试填补。
	}
	if logChanged {
		n.persist() // 日志有新增/覆盖，需持久化
	}

	// 5) 推进 commitIndex。
	if args.LeaderCommit > n.commitIndex {
		n.commitIndex = min(args.LeaderCommit, len(n.log)-1)
		n.applyPending()
	}

	reply.Success = true
	reply.MatchIndex = len(n.log) - 1
	return reply
}

// min 返回两个 int 中的较小者。
func min(a, b int) int {
	if a <= b {
		return a
	}
	return b
}
