// Package bsonutil 提供跨包共享的 BSON 值归一化工具。
//
// 背景：engine 与 query 等包中此前各自实现了语义相同的类型转换函数
// （toNumber/toFloat、toSlice、toMap/asBSONM），造成重复代码与维护负担。
// 本包将这些通用转换收敛到一处，供各包统一复用，消除重复、保证行为一致。
//
// 说明：bson.A 与 primitive.A、bson.M 与 primitive.M 分别是同一底层类型的别名，
// 故这里用 primitive.* 实现即可同时兼容 bson.* 表示。
package bsonutil

import "go.mongodb.org/mongo-driver/bson/primitive"

// ToFloat 将常见数字类型（int/int32/int64/float64）统一转换为 float64。
// 返回 (值, true)；非数字类型返回 (0, false)。
func ToFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

// ToSlice 将各种数组表示（[]any / primitive.A，即 bson.A）统一转换为 []any。
// 非数组类型返回 (nil, false)。
func ToSlice(v any) ([]any, bool) {
	switch a := v.(type) {
	case []any:
		return a, true
	case primitive.A:
		return []any(a), true
	default:
		return nil, false
	}
}

// ToMap 将各种文档表示（map[string]any / primitive.M（bson.M）/ primitive.D（bson.D））
// 统一转换为 map[string]any。primitive.D 为有序键值对，转换后按键存取。
// 非文档类型返回 (nil, false)。
func ToMap(v any) (map[string]any, bool) {
	switch d := v.(type) {
	case map[string]any:
		return d, true
	case primitive.M:
		return map[string]any(d), true
	case primitive.D:
		m := make(map[string]any, len(d))
		for _, e := range d {
			m[e.Key] = e.Value
		}
		return m, true
	default:
		return nil, false
	}
}
