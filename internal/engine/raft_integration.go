// Package engine 的 Raft 集成：将 Raft 节点角色变化映射到引擎的复制角色。
//
// 当 Raft 节点晋升为 leader 时，调用引擎的 Promote() 使其接受写入；
// 当 Raft 节点退为 follower 时，调用引擎的 Demote() 使其拒绝写入（只读）。
// 通过这种方式，godb 的写入路径无需感知 Raft 协议细节，仅通过引擎的复制角色
// 守卫（checkWritable）自然实现"只有 leader 可写"的分布式约束。
//
// 使用方式：
//
//	eng := engine.New(store, metrics)
//	eng.EnableOplogPersistent(dataDir, 0)
//	raftNode := engine.NewRaftNode(eng, raft.Config{
//	    ID:      "node-0",
//	    Peers:   []string{"node-1", "node-2"},
//	    ...
//	})
//	raftNode.Start()
//	defer raftNode.Stop()
package engine

import (
	"github.com/gomongo/godb/internal/raft"
)

// NewRaftNode 创建一个 Raft 节点，并将其 OnRoleChange 回调绑定到引擎的 Promote/Demote。
//
// 参数：
//   - eng: godb 引擎实例，用于在角色变化时切换写入权限；
//   - cfg: Raft 节点配置（ID、Peers、Transport 等）。注意：cfg.OnRoleChange 会被
//     本函数覆盖以绑定引擎；如需额外回调（如日志），请通过 cfg.ApplyFunc 传递。
//
// 返回已初始化但尚未启动的 Raft 节点，调用方需在适当时机调用 Start() 与 Stop()。
func NewRaftNode(eng *Engine, cfg raft.Config) *raft.Node {
	// 保留调用方传入的 ApplyFunc（状态机应用），但封装 OnRoleChange。
	applyFn := cfg.ApplyFunc
	cfg.OnRoleChange = func(role raft.Role, term uint64) {
		switch role {
		case raft.Leader:
			eng.Promote()
		case raft.Follower, raft.Candidate:
			eng.Demote()
		}
	}
	cfg.ApplyFunc = applyFn
	return raft.NewNode(cfg)
}
