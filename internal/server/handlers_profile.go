// Package server 的分析器命令处理器。
//
// 实现三类入口：
//   - profile / setProfilingLevel：设置或查询分析级别与慢命令阈值；
//   - find on <db>.system.profile：读取内存中的慢查询记录。
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// handleProfile 处理 profile / setProfilingLevel 命令。
//
// 命令形式：{profile: <level>, slowms: <ms>} 或 {setProfilingLevel: <level>, slowms: <ms>}。
//   - level = -1：仅查询当前状态，不修改；
//   - level ∈ {0,1,2}：设置分析级别；
//   - slowms（可选）：设置慢命令阈值（毫秒）。
//
// 响应包含设置前的 was（旧级别）与 slowms（旧阈值），对齐 MongoDB profile 命令。
func (s *Server) handleProfile(ctx *commandContext) bson.D {
	cmdName, cmdVal := firstKey(ctx.command)
	_ = cmdName
	level := intFromCommand(cmdVal)
	slowMS := int64(intFromCommand(lookup(ctx.command, "slowms")))

	// level=-1：仅查询当前状态。
	if level < 0 {
		curLevel, curSlow := s.prof.status()
		return bson.D{
			{Key: "was", Value: int32(curLevel)},
			{Key: "slowms", Value: int32(curSlow)},
			{Key: "ok", Value: 1.0},
		}
	}
	if level > profileAll {
		return errorResponse(errs.Newf(errs.CodeBadValue, "非法的分析级别: %d（应为 0/1/2）", level))
	}

	oldLevel, oldSlow := s.prof.setLevel(level, slowMS)
	return bson.D{
		{Key: "was", Value: int32(oldLevel)},
		{Key: "slowms", Value: int32(oldSlow)},
		{Key: "ok", Value: 1.0},
	}
}

// handleFindProfile 读取 <db>.system.profile：返回该库的慢查询记录。
// 结果以 cursor.firstBatch 形式返回（与普通 find 一致），支持 batchSize 分批。
func (s *Server) handleFindProfile(ctx *commandContext) bson.D {
	records := s.prof.query(ctx.dbName)
	ns := ctx.namespace("system.profile")
	batchSize := batchSizeFromCommand(lookup(ctx.command, "batchSize"))
	first, cursorID := s.makeFirstBatch(ns, records, batchSize)
	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: cursorID},
			{Key: "ns", Value: ns},
			{Key: "firstBatch", Value: first},
		}},
		{Key: "ok", Value: 1.0},
	}
}
