// Package server 的变更流（Change Streams）命令支持。
//
// MongoDB 变更流通过 aggregate 管道的首阶段 $changeStream 开启，服务端返回一个
// 非零 cursor.id 的长驻游标；客户端随后不断 getMore 拉取新的变更事件。本文件把
// 引擎层的变更事件源（engine.WatchChanges）接入线路协议：
//   - 识别 aggregate 管道是否以 $changeStream 开头；
//   - 以“当前最新 opTime”为起点注册变更流长驻游标；
//   - getMore 时增量拉取该游标命名空间上的新事件。
package server

import (
	"go.mongodb.org/mongo-driver/bson"
)

// isChangeStreamPipeline 判定聚合管道是否以 $changeStream 阶段开头。
func isChangeStreamPipeline(stages []bson.M) bool {
	if len(stages) == 0 {
		return false
	}
	_, ok := stages[0]["$changeStream"]
	return ok
}

// changeStreamScope 依据 aggregate 命令解析变更流的命名空间过滤：
//   - 集合级：aggregate 值为集合名 -> "db.coll"；
//   - 数据库级：aggregate 值为 1（数值） -> "db."（前缀匹配该库所有集合）。
func changeStreamScope(ctx *commandContext) (ns, watchNS string) {
	coll, collVal := firstKey(ctx.command)
	_ = coll
	if name, ok := collVal.(string); ok && name != "" {
		full := ctx.namespace(name)
		return full, full
	}
	// 数据库级订阅。
	return ctx.dbName + ".$cmd", ctx.dbName + "."
}

// handleChangeStream 开启一个变更流长驻游标，返回带非零 cursor.id 的响应。
// 起点为当前最新 opTime：仅推送开启之后发生的变更（对齐 MongoDB 默认行为）。
func (s *Server) handleChangeStream(ctx *commandContext) bson.D {
	ns, watchNS := changeStreamScope(ctx)
	start := ctx.engine.OplogLastOpTime()

	// 变更事件源：把引擎的 ChangeEvent 转换为 change event 文档。
	src := &changeStreamSrc{
		watch: func(nsFilter string, after int64) []bson.M {
			events := ctx.engine.WatchChanges(nsFilter, after)
			out := make([]bson.M, 0, len(events))
			for _, ev := range events {
				out = append(out, ev.ToDocument())
			}
			return out
		},
	}
	cursorID := s.cursors.registerWatch(ns, watchNS, start, src)

	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: cursorID},
			{Key: "ns", Value: ns},
			{Key: "firstBatch", Value: bson.A{}}, // 开启时无历史事件，首批为空
		}},
		{Key: "ok", Value: 1.0},
	}
}
