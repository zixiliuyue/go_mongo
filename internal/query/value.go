// Package query 的文档取值辅助工具。
//
// MongoDB 支持通过点号路径（如 "a.b.c"）访问嵌套文档字段，
// 也支持在数组上进行字段匹配。本文件提供这些取值能力，
// 并统一将文档/数组归一化为 Go 原生类型，屏蔽 bson 的多种表示。
package query

import (
	"strings"

	"github.com/gomongo/godb/internal/bsonutil"
)

// toMap 将各种文档表示统一转换为 map[string]any（委托 bsonutil 统一实现）。
func toMap(v any) (map[string]any, bool) {
	return bsonutil.ToMap(v)
}

// toSlice 将各种数组表示统一转换为 []any（委托 bsonutil 统一实现）。
func toSlice(v any) ([]any, bool) {
	return bsonutil.ToSlice(v)
}

// resolveField 根据点号路径从文档中取值，支持嵌套文档与数组遍历。
//
// 返回所有匹配到的候选值集合：因为路径穿越数组时，会对数组的每个元素
// 继续解析，从而可能产生多个候选值（MongoDB 的数组字段匹配语义）。
// 第二个返回值表示路径是否至少解析到一个存在的值。
//
// 说明：本函数每次调用都会 strings.Split 路径。在“批量匹配”热点中，应优先使用
// splitPath 在编译期预切分一次、再通过 resolveFieldParts 复用，避免每文档重复切分。
func resolveField(doc any, path string) ([]any, bool) {
	return resolveFieldParts(doc, splitPath(path))
}

// resolveFieldParts 是 resolveField 的“预切分”版本：直接接收已切分好的路径段，
// 避免在每次匹配（每个文档）时重复执行 strings.Split，是批量查询的性能关键路径。
func resolveFieldParts(doc any, parts []string) ([]any, bool) {
	results := resolvePathParts([]any{doc}, parts)
	return results, len(results) > 0
}

// splitPath 将点号路径切分为路径段。空路径返回空切片。
// 该函数供编译期一次性调用，切分结果被条件节点缓存复用。
func splitPath(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(path, ".")
}

// ResolveField 是 resolveField 的导出版本，供 engine 层的聚合表达式取值使用。
// 语义与 resolveField 完全一致：按点号路径解析文档，返回候选值集合与是否命中。
func ResolveField(doc any, path string) ([]any, bool) {
	return resolveField(doc, path)
}

// resolvePathParts 对当前候选值集合逐段解析路径，返回最终候选值集合。
// 采用广度式展开：每一段都可能因数组而扩展候选集。
func resolvePathParts(current []any, parts []string) []any {
	if len(parts) == 0 {
		return current
	}

	key := parts[0]
	rest := parts[1:]
	var next []any

	for _, cur := range current {
		// 情况一：当前值是文档，直接按键取子值。
		if m, ok := toMap(cur); ok {
			if val, exists := m[key]; exists {
				next = append(next, resolvePathParts([]any{val}, rest)...)
			}
			continue
		}

		// 情况二：当前值是数组，对每个元素尝试用相同的 key 继续解析，
		// 实现 MongoDB “数组中元素文档字段匹配”的语义。
		if arr, ok := toSlice(cur); ok {
			for _, elem := range arr {
				if m, ok := toMap(elem); ok {
					if val, exists := m[key]; exists {
						next = append(next, resolvePathParts([]any{val}, rest)...)
					}
				}
			}
		}
	}
	return next
}
