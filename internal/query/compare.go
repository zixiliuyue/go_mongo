// Package query 实现与 MongoDB 兼容的查询匹配引擎。
//
// 本文件负责“值比较”这一底层能力：MongoDB 的比较运算（$gt/$lt 等）
// 需要在不同 BSON 类型之间定义一致的排序规则。这里实现了简化版的
// BSON 规范比较顺序，覆盖数据库常见类型。
package query

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// typeOrder 返回某个值在 BSON 规范排序中的“类型序号”。
//
// MongoDB 在比较不同类型的值时，先按类型序号排序，序号相同（同类）再按值比较。
// 这里只覆盖本数据库支持的类型，序号相对顺序与 MongoDB 官方一致：
// Null < 数字 < 字符串 < 文档 < 数组 < 布尔 < 时间 < ObjectID。
func typeOrder(v any) int {
	switch v.(type) {
	case nil:
		return 0
	case int32, int64, float64, int:
		return 1
	case string:
		return 2
	case primitive.M, primitive.D, map[string]any:
		return 3
	case primitive.A, []any:
		return 4
	case bool:
		return 5
	case primitive.DateTime:
		return 6
	case primitive.ObjectID:
		return 7
	default:
		return 8
	}
}

// bsonTypeName 返回某个值的 BSON 类型别名（小写），供 $type 操作符使用。
// 类型列表与 MongoDB 官方 $type 字符串别名对齐。
func bsonTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "bool"
	case int32, int64, int, float64:
		return "double" // $type 在 MongoDB 中将所有数字类型视为 "double"（BSON type 1）
	case primitive.ObjectID:
		return "objectId"
	case primitive.DateTime:
		return "date"
	case primitive.M, primitive.D, map[string]any:
		return "object"
	case primitive.A, []any:
		return "array"
	default:
		return "undefined"
	}
}

// toFloat 尝试将数字类型统一转换为 float64，返回值与是否为数字的标志。
// 统一为 float64 便于跨 int/int64/float64 做数值比较。
func toFloat(v any) (float64, bool) {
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

// CompareValues 比较两个值 a、b，返回：
//
//	-1 表示 a < b；0 表示 a == b；1 表示 a > b。
//
// 该函数是 compare 的公开导出版本，供 engine 层排序等场景使用。
// 比较规则：先比类型序号，类型不同直接按序号比较；
// 类型相同则按各自的自然顺序比较。
func CompareValues(a, b any) int {
	return compare(a, b)
}

// compare 比较两个值 a、b，返回：
//
//	-1 表示 a < b；0 表示 a == b；1 表示 a > b。
//
// 比较规则：先比类型序号，类型不同直接按序号比较；
// 类型相同则按各自的自然顺序比较。此函数是所有比较型操作符的基石。
func compare(a, b any) int {
	ta, tb := typeOrder(a), typeOrder(b)
	if ta != tb {
		// 类型不同：按类型序号决定大小。
		return cmpInt(ta, tb)
	}

	// 类型相同（或同为数字类），按具体类型比较。
	switch ta {
	case 0: // 均为 null，视为相等
		return 0
	case 1: // 数字：统一转 float64 比较
		fa, _ := toFloat(a)
		fb, _ := toFloat(b)
		return cmpFloat(fa, fb)
	case 2: // 字符串：按字典序
		return cmpString(a.(string), b.(string))
	case 5: // 布尔：false < true
		return cmpBool(a.(bool), b.(bool))
	case 6: // 时间：按毫秒时间戳
		return cmpInt64(int64(a.(primitive.DateTime)), int64(b.(primitive.DateTime)))
	case 7: // ObjectID：按字节序
		return cmpObjectID(a.(primitive.ObjectID), b.(primitive.ObjectID))
	default:
		// 文档、数组等复杂类型不参与大小比较，视为相等（仅相等判断有意义）。
		return 0
	}
}

// equalValue 判断两个值是否相等，供 $eq / $ne 及隐式相等匹配使用。
// 对数组做逐元素比较，对文档做键值递归比较。
func equalValue(a, b any) bool {
	// 数组相等：长度与逐元素均相等。
	if arrA, okA := toSlice(a); okA {
		arrB, okB := toSlice(b)
		if !okB || len(arrA) != len(arrB) {
			return false
		}
		for i := range arrA {
			if !equalValue(arrA[i], arrB[i]) {
				return false
			}
		}
		return true
	}

	// 文档相等：键集合与对应值均相等。
	if docA, okA := toMap(a); okA {
		docB, okB := toMap(b)
		if !okB || len(docA) != len(docB) {
			return false
		}
		for k, va := range docA {
			vb, ok := docB[k]
			if !ok || !equalValue(va, vb) {
				return false
			}
		}
		return true
	}

	// 标量类型：复用 compare，结果为 0 即相等。
	return compare(a, b) == 0
}

// 下列 cmpXxx 为基础类型比较的小工具函数，保持 compare 主体简洁。

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func cmpBool(a, b bool) int {
	if a == b {
		return 0
	}
	if !a { // false < true
		return -1
	}
	return 1
}

func cmpObjectID(a, b primitive.ObjectID) int {
	for i := 0; i < 12; i++ {
		if a[i] != b[i] {
			return cmpInt(int(a[i]), int(b[i]))
		}
	}
	return 0
}
