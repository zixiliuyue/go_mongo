// Package engine 的复制角色与故障提升（replication role & failover）。
//
// 背景与动机：
//
//	建议7 已实现基于 oplog 的异步主从复制（见 replication.go）。本文件在其之上补齐
//	“角色管理”这一层：为引擎节点引入 primary（主）/ secondary（从）角色语义，
//	并据此实施写保护与故障提升：
//	  - primary：可读可写，是复制事件源；
//	  - secondary：只读，拒绝客户端直接写入（写入应发往 primary，再由复制流同步过来）；
//	  - Promote：把 secondary 提升为 primary（故障切换时手动/自动触发）；
//	  - Demote：把 primary 降级为 secondary（旧主恢复后避免脑裂）。
//
// 写保护实现：所有对外写入路径（InsertOne/update/delete/复合写/事务提交）在真正
// 落盘前调用 checkWritable；secondary 角色下返回 CodeNotWritablePrimary，从而拒绝写。
// 复制流的重放（ApplyOplogEntry / replicaUpsert / replicaDelete）不经此检查——
// 从节点正是通过复制重放来接收数据，属内部同步而非客户端写入。
//
// 设计取舍（最小可用）：角色为单机进程内状态，不实现分布式选主/多数派仲裁；
// 自动故障提升由外部编排（如探活脚本）调用 Promote 完成，本层只提供机制。
package engine

import (
	"sync/atomic"

	"github.com/gomongo/godb/internal/errs"
)

// ReplRole 表示节点的复制角色。
type ReplRole int32

const (
	// RolePrimary 主节点：可读可写，是复制事件源。
	RolePrimary ReplRole = iota
	// RoleSecondary 从节点：只读，拒绝客户端直接写入。
	RoleSecondary
)

// String 返回角色的可读名称。
func (r ReplRole) String() string {
	switch r {
	case RolePrimary:
		return "primary"
	case RoleSecondary:
		return "secondary"
	default:
		return "unknown"
	}
}

// Role 返回当前引擎的复制角色。未显式设置时默认为 primary（兼容单机既有行为）。
func (e *Engine) Role() ReplRole {
	return ReplRole(atomic.LoadInt32(&e.role))
}

// IsPrimary 报告当前节点是否为主节点（可写）。
func (e *Engine) IsPrimary() bool {
	return e.Role() == RolePrimary
}

// SetRole 直接设置复制角色（primary/secondary）。供初始化与测试使用。
func (e *Engine) SetRole(role ReplRole) {
	atomic.StoreInt32(&e.role, int32(role))
}

// Promote 将节点提升为主节点（primary）。故障切换时对从节点调用，使其接管写流量。
// 幂等：已是 primary 时无副作用。
func (e *Engine) Promote() {
	e.SetRole(RolePrimary)
}

// Demote 将节点降级为从节点（secondary）。旧主恢复后调用以避免双主脑裂。
// 幂等：已是 secondary 时无副作用。
func (e *Engine) Demote() {
	e.SetRole(RoleSecondary)
}

// checkWritable 在客户端写入路径落盘前调用：secondary 角色下拒绝写并返回错误。
// primary 角色（默认）放行，保持单机既有行为不变。
func (e *Engine) checkWritable() error {
	if e.Role() == RoleSecondary {
		return errs.New(errs.CodeNotWritablePrimary, "当前节点为从节点（只读），写操作请发往主节点")
	}
	return nil
}
