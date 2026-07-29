// Package server 的复制集（replica set）命令处理器。
//
// 实现 MongoDB 兼容的复制集管理命令，供运维/监控工具与驱动使用：
//   - replSetGetStatus: 返回当前节点的复制角色与状态信息；
//   - replSetStepUp:     手动将当前节点提升为主（Promote）；
//   - replSetStepDown:   将当前节点降级为从（Demote），供旧主恢复后避免脑裂。
//
// 这些命令在单机环境下也可工作（当前角色始终为 primary），
// 在启用了主从复制的部署中发挥实际作用。
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// handleReplSetGetStatus 返回复制集状态。
//
// 响应结构（简化版，对齐 MongoDB 字段名）：
//   - set: 复制集名称（固定 "godb"）
//   - myState: 数字状态码（1=primary, 2=secondary）
//   - members: 复制集成员列表（当前仅返回本节点）
//   - ok: 1
func (s *Server) handleReplSetGetStatus(ctx *commandContext) bson.D {
	role := s.engine.Role()
	state := 1 // primary
	if role == engine.RoleSecondary {
		state = 2
	}
	return bson.D{
		{Key: "set", Value: "godb"},
		{Key: "myState", Value: int32(state)},
		{Key: "members", Value: bson.A{bson.D{
			{Key: "_id", Value: int32(0)},
			{Key: "name", Value: "127.0.0.1:27017"},
			{Key: "state", Value: int32(state)},
			{Key: "stateStr", Value: role.String()},
			{Key: "self", Value: true},
		}}},
		{Key: "ok", Value: 1.0},
	}
}

// handleReplSetStepUp 将当前节点提升为主节点（Promote）。
// 幂等：已是主节点时返回成功。
func (s *Server) handleReplSetStepUp(ctx *commandContext) bson.D {
	s.engine.Promote()
	return bson.D{
		{Key: "msg", Value: "节点已提升为主节点"},
		{Key: "ok", Value: 1.0},
	}
}

// handleReplSetStepDown 将当前节点降级为从节点（Demote）。
// 幂等：已是从节点时返回成功。force 参数可指定是否强制降级。
func (s *Server) handleReplSetStepDown(ctx *commandContext) bson.D {
	// 检查：不允许从 primary 空降级（需指定 force 或 seconds）。
	secs := intFromCommand(lookup(ctx.command, "replSetStepDown"))
	force, _ := lookup(ctx.command, "force").(bool)
	if s.engine.IsPrimary() && !force && secs <= 0 {
		return errorResponse(errs.New(errs.CodeBadValue, "降级主节点需要指定 force 或 seconds 参数"))
	}
	s.engine.Demote()
	return bson.D{
		{Key: "msg", Value: "节点已降级为从节点"},
		{Key: "ok", Value: 1.0},
	}
}
