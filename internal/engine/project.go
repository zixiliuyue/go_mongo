// Package engine 的字段投影（projection）实现。
//
// 投影用于在查询返回时裁剪文档字段，语义与 MongoDB 对齐：
//   - 包含式投影 {field: 1}：仅返回列出的字段（外加默认的 _id）；
//   - 排除式投影 {field: 0}：返回除列出字段外的所有字段；
//   - _id 特殊规则：默认始终包含，可用 {_id: 0} 显式排除；
//   - 除 _id 外，包含式与排除式不可混用（MongoDB 约定）；
//   - 支持点号嵌套路径，如 {"a.b": 1} 仅保留嵌套子字段。
package engine

import (
	"strings"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// projection 是编译后的投影规则，可复用于多个文档。
type projection struct {
	fields  []string // 参与投影的字段路径（点号形式），已排除 _id 的独立处理
	include bool     // true 表示包含式；false 表示排除式
	keepID  bool     // 是否保留 _id 字段
}

// projectionValueTruthy 判断投影规格中的值是“包含”(真) 还是“排除”(假)。
// MongoDB 接受 1/true/非零 表示包含，0/false 表示排除。
func projectionValueTruthy(v any) bool {
	switch n := v.(type) {
	case bool:
		return n
	case int:
		return n != 0
	case int32:
		return n != 0
	case int64:
		return n != 0
	case float64:
		return n != 0
	default:
		// 其他类型（如表达式投影）本实现不支持，保守视为包含。
		return true
	}
}

// compileProjection 将投影规格文档编译为 projection。
// spec 为 nil 或空文档时返回 nil，表示不做投影（返回完整文档）。
func compileProjection(spec bson.M) (*projection, error) {
	if len(spec) == 0 {
		return nil, nil
	}

	p := &projection{keepID: true}
	// modeSet 标记是否已确定包含/排除模式（_id 不参与模式判定）。
	modeSet := false

	for field, val := range spec {
		truthy := projectionValueTruthy(val)

		if field == "_id" {
			// _id 单独控制是否保留，不决定整体模式。
			p.keepID = truthy
			continue
		}

		if !modeSet {
			p.include = truthy
			modeSet = true
		} else if p.include != truthy {
			// 除 _id 外，不允许混用包含与排除。
			return nil, errs.New(errs.CodeBadValue, "投影不能混用包含（1）与排除（0）")
		}

		p.fields = append(p.fields, field)
	}

	// 仅指定了 {_id: 0/1}，未指定其他字段：视为排除式（_id 之外全部保留）。
	if !modeSet {
		p.include = false
	}
	return p, nil
}

// apply 将投影应用到单个文档，返回裁剪后的新文档（不修改入参）。
func (p *projection) apply(doc bson.M) bson.M {
	if p == nil {
		return doc
	}

	if p.include {
		return p.applyInclude(doc)
	}
	return p.applyExclude(doc)
}

// applyInclude 处理包含式投影：从空文档出发，仅拷贝命中的字段路径。
func (p *projection) applyInclude(doc bson.M) bson.M {
	out := bson.M{}
	for _, field := range p.fields {
		copyPath(doc, out, strings.Split(field, "."))
	}
	// _id 默认包含（除非显式排除）。
	if p.keepID {
		if id, ok := doc["_id"]; ok {
			out["_id"] = id
		}
	}
	return out
}

// applyExclude 处理排除式投影：深拷贝文档后，删除命中的字段路径。
func (p *projection) applyExclude(doc bson.M) bson.M {
	out := deepCopyDoc(doc)
	for _, field := range p.fields {
		deletePath(out, strings.Split(field, "."))
	}
	if !p.keepID {
		delete(out, "_id")
	}
	return out
}

// copyPath 将 src 中 parts 指定的嵌套路径拷贝到 dst（按需创建中间层文档）。
func copyPath(src, dst bson.M, parts []string) {
	if len(parts) == 0 {
		return
	}
	key := parts[0]
	val, exists := src[key]
	if !exists {
		return
	}

	// 末段：直接拷贝值。
	if len(parts) == 1 {
		dst[key] = val
		return
	}

	// 中间段：值须是子文档才能继续下探。
	sub, ok := asBSONM(val)
	if !ok {
		return
	}
	child, ok := dst[key].(bson.M)
	if !ok {
		child = bson.M{}
		dst[key] = child
	}
	copyPath(sub, child, parts[1:])
}

// deletePath 从 doc 中删除 parts 指定的嵌套路径字段。
func deletePath(doc bson.M, parts []string) {
	if len(parts) == 0 {
		return
	}
	key := parts[0]
	if len(parts) == 1 {
		delete(doc, key)
		return
	}
	sub, ok := doc[key].(bson.M)
	if !ok {
		return
	}
	deletePath(sub, parts[1:])
}

// deepCopyDoc 深拷贝文档，避免投影修改影响原始文档（嵌套文档同样拷贝）。
func deepCopyDoc(doc bson.M) bson.M {
	out := make(bson.M, len(doc))
	for k, v := range doc {
		if sub, ok := v.(bson.M); ok {
			out[k] = deepCopyDoc(sub)
			continue
		}
		out[k] = v
	}
	return out
}
