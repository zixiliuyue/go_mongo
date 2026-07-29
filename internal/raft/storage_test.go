// Package raft 的持久状态存储测试。
//
// 覆盖：内存存储读写、文件存储原子落盘与加载、节点重启后恢复持久状态、
// 以及“崩溃后不二次投票”这一关键安全性场景。
package raft

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMemoryStorageSaveLoad 验证内存存储的基本读写与深拷贝隔离。
func TestMemoryStorageSaveLoad(t *testing.T) {
	m := NewMemoryStorage()
	// 未保存时 Load 应返回 loaded=false。
	if _, ok, _ := m.Load(); ok {
		t.Fatal("未保存时不应有历史状态")
	}
	log := []LogEntry{{Term: 0}, {Term: 1, Command: []byte("a")}}
	if err := m.Save(PersistentState{CurrentTerm: 3, VotedFor: "n1", Log: log}); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	// 修改原切片不应影响已保存快照（验证深拷贝）。
	log[1].Command = []byte("modified")

	got, ok, err := m.Load()
	if err != nil || !ok {
		t.Fatalf("加载失败: ok=%v err=%v", ok, err)
	}
	if got.CurrentTerm != 3 || got.VotedFor != "n1" || len(got.Log) != 2 {
		t.Fatalf("加载结果异常: %+v", got)
	}
	if string(got.Log[1].Command) != "a" {
		t.Fatalf("深拷贝失效：快照被外部修改影响，得到 %s", got.Log[1].Command)
	}
}

// TestFileStorageSaveLoad 验证文件存储的落盘与加载。
func TestFileStorageSaveLoad(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileStorage(dir)
	if err != nil {
		t.Fatalf("创建文件存储失败: %v", err)
	}
	// 首次加载（无文件）应返回 loaded=false。
	if _, ok, _ := fs.Load(); ok {
		t.Fatal("首次加载不应有历史状态")
	}
	state := PersistentState{CurrentTerm: 7, VotedFor: "n2", Log: []LogEntry{{Term: 0}, {Term: 7, Command: []byte("x")}}}
	if err := fs.Save(state); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	// 确认状态文件已生成。
	if _, err := os.Stat(filepath.Join(dir, raftStateFileName)); err != nil {
		t.Fatalf("状态文件应存在: %v", err)
	}

	// 用新的 FileStorage 实例加载（模拟进程重启）。
	fs2, _ := NewFileStorage(dir)
	got, ok, err := fs2.Load()
	if err != nil || !ok {
		t.Fatalf("重启加载失败: ok=%v err=%v", ok, err)
	}
	if got.CurrentTerm != 7 || got.VotedFor != "n2" || len(got.Log) != 2 {
		t.Fatalf("重启加载结果异常: %+v", got)
	}
}

// TestNodeRecoversPersistentState 验证节点重启后从存储恢复任期、投票与日志。
func TestNodeRecoversPersistentState(t *testing.T) {
	store := NewMemoryStorage()

	// 第一阶段：节点参与投票，持久状态被写入存储。
	n1 := NewNode(Config{ID: "n0", Peers: []string{"n1", "n2"}, Storage: store})
	// 收到候选人 n1 的拉票并投票。
	if r := n1.handleRequestVote(&RequestVoteArgs{Term: 5, CandidateID: "n1"}); !r.VoteGranted {
		t.Fatal("首次应投票给 n1")
	}
	if n1.Term() != 5 || n1.votedFor != "n1" {
		t.Fatalf("投票后状态异常: term=%d votedFor=%s", n1.Term(), n1.votedFor)
	}

	// 第二阶段：用同一存储新建节点（模拟崩溃重启）。
	n2 := NewNode(Config{ID: "n0", Peers: []string{"n1", "n2"}, Storage: store})
	if n2.Term() != 5 {
		t.Fatalf("重启后应恢复任期 5，实际 %d", n2.Term())
	}
	if n2.votedFor != "n1" {
		t.Fatalf("重启后应恢复投票记录 n1，实际 %s", n2.votedFor)
	}
}

// TestNoDoubleVoteAfterRestart 验证崩溃重启后同一任期不会二次投票（选举安全性关键场景）。
func TestNoDoubleVoteAfterRestart(t *testing.T) {
	store := NewMemoryStorage()

	// 节点在任期 5 投票给 n1。
	n := NewNode(Config{ID: "n0", Peers: []string{"n1", "n2"}, Storage: store})
	n.handleRequestVote(&RequestVoteArgs{Term: 5, CandidateID: "n1"})

	// 崩溃重启：用同一存储重建节点。
	restarted := NewNode(Config{ID: "n0", Peers: []string{"n1", "n2"}, Storage: store})

	// 同任期另一个候选人 n2 来拉票：因已投给 n1 且状态已恢复，必须拒绝。
	reply := restarted.handleRequestVote(&RequestVoteArgs{Term: 5, CandidateID: "n2"})
	if reply.VoteGranted {
		t.Fatal("重启后同任期不应二次投票给 n2（违反选举安全性）")
	}
}

// TestNodeLogPersistedOnPropose 验证 leader 追加日志后被持久化。
func TestNodeLogPersistedOnPropose(t *testing.T) {
	store := NewMemoryStorage()
	n := NewNode(Config{ID: "n0", Peers: nil, Storage: store}) // 单节点集群
	// 单节点：直接设为 leader 以便 Propose。
	n.mu.Lock()
	n.currentTerm = 1
	n.role = Leader
	n.mu.Unlock()

	ok, idx, _ := n.Propose([]byte("cmd"))
	if !ok || idx != 1 {
		t.Fatalf("单节点 leader 应受理提案: ok=%v idx=%d", ok, idx)
	}
	// 存储中应含该日志。
	got, _, _ := store.Load()
	if len(got.Log) != 2 || string(got.Log[1].Command) != "cmd" {
		t.Fatalf("日志应被持久化: %+v", got.Log)
	}
}
