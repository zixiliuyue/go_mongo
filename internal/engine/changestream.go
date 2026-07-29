// Package engine 的变更流（Change Streams）数据源。
//
// 变更流让客户端订阅集合/数据库上的写操作（insert/update/delete），实现缓存失效、
// 实时同步、事件驱动等场景。本文件在内存 oplog（见 oplog.go）之上，提供按命名空间
// 过滤、按 opTime 增量拉取的变更事件视图，并把内部 OplogEntry 转换为 MongoDB
// change event 文档结构（含 _id/operationType/ns/documentKey/fullDocument）。
//
// 设计取舍：
//   - 变更事件来源于内存 oplog，为“近实时订阅”，不做持久化与全量回溯；
//   - resumeToken 以 opTime 编码，客户端可携带上次 token 断点续读（best-effort，
//     仅在事件仍保留于 oplog 环形缓冲内时可续）。
package engine

import (
	"strings"

	"go.mongodb.org/mongo-driver/bson"
)

// ChangeEvent 是对外暴露的变更流事件，字段对齐 MongoDB change stream 文档。
type ChangeEvent struct {
	ResumeToken   int64       // 续读令牌（本实现以 opTime 编码）
	OperationType oplogOpType // 操作类型：insert/update/delete
	Namespace     string      // 命名空间 "db.coll"
	DocumentKey   bson.M      // 变更文档主键 {_id: ...}
	FullDocument  bson.M      // insert/update 的完整文档；delete 时为 nil
}

// WatchChanges 返回 opTime 大于 after、且命名空间匹配 nsFilter 的变更事件。
//
// nsFilter 语义：
//   - "":            匹配全部命名空间（整实例级订阅）；
//   - "db.":         匹配某数据库下所有集合（以 "db." 前缀匹配，需以 '.' 结尾）；
//   - "db.coll":     精确匹配单个集合。
//
// 返回事件按 opTime 升序。oplog 未启用时返回 nil。
func (e *Engine) WatchChanges(nsFilter string, after int64) []ChangeEvent {
	entries := e.OplogSince(after)
	if entries == nil {
		return nil
	}
	out := make([]ChangeEvent, 0, len(entries))
	for _, en := range entries {
		if !nsMatch(nsFilter, en.Namespace) {
			continue
		}
		ev := ChangeEvent{
			ResumeToken:   en.OpTime,
			OperationType: en.Op,
			Namespace:     en.Namespace,
			DocumentKey:   en.DocKey,
		}
		if en.Op != opDelete {
			ev.FullDocument = en.Doc
		}
		out = append(out, ev)
	}
	return out
}

// nsMatch 依据 nsFilter 判定某命名空间是否匹配（规则见 WatchChanges 注释）。
func nsMatch(nsFilter, ns string) bool {
	switch {
	case nsFilter == "":
		return true
	case strings.HasSuffix(nsFilter, "."):
		return strings.HasPrefix(ns, nsFilter)
	default:
		return ns == nsFilter
	}
}

// ToDocument 将变更事件转换为 MongoDB 风格的 change event 文档。
func (ev ChangeEvent) ToDocument() bson.M {
	db, coll := splitNamespace(ev.Namespace)
	doc := bson.M{
		"_id":           bson.M{"_data": ev.ResumeToken}, // resumeToken
		"operationType": string(ev.OperationType),
		"ns":            bson.M{"db": db, "coll": coll},
		"documentKey":   ev.DocumentKey,
	}
	if ev.FullDocument != nil {
		doc["fullDocument"] = ev.FullDocument
	}
	return doc
}
