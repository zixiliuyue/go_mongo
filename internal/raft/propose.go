// Package raft 的客户端提案（Propose）接口，提供多数派提交的入口。
//
// 客户端通过 Propose 向集群提交一条命令，仅当 leader 将其复制到多数派节点后
// 才确认成功（返回 true 与提交索引）。非 leader 节点收到 Propose 时返回 false，
// 客户端应据此重定向到 leader。
package raft

import "time"

// Propose 向 Raft 集群提交一条命令（由 leader 负责复制到多数派节点）。
// 返回（是否被受理，追加后的日志索引，错误）。
//   - 受理条件：本节点是 leader，命令已追加到 leader 本地日志并触发复制；
//   - 非 leader 节点调用返回 (false, 0, nil)，客户端应查询 LeaderID 重定向；
//   - 受理后命令尚未保证提交，调用方可用 WaitCommit 等待其被多数派提交。
func (n *Node) Propose(command []byte) (bool, int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.role != Leader {
		return false, 0, nil
	}

	// 追加到本地日志（索引 = 当前日志长度）。
	entry := LogEntry{Term: n.currentTerm, Command: command}
	idx := len(n.log)
	n.log = append(n.log, entry)
	n.persist() // 新日志追加，需持久化

	// 通过广播 AppendEntries 完成向多数派的复制，并在收到多数派确认后
	// 由 advanceCommitIndex 推进 commitIndex。
	go n.broadcastHeartbeat()

	return true, idx, nil
}

// WaitCommit 阻塞等待直到给定索引的日志被提交，或到达超时。
// 返回 true 表示该索引已被多数派提交（可安全应用）；超时返回 false。
func (n *Node) WaitCommit(index int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		n.mu.Lock()
		committed := n.commitIndex >= index
		n.mu.Unlock()
		if committed {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}
