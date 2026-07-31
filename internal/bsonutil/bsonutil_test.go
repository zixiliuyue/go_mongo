// Package bsonutil 的单元测试：覆盖数字/数组/文档三类归一化转换的正常与异常场景。
package bsonutil

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestToFloat 覆盖 int/int32/int64/float64 与非数字类型。
func TestToFloat(t *testing.T) {
	cases := []struct {
		in   any
		want float64
		ok   bool
	}{
		{int(3), 3, true},
		{int32(4), 4, true},
		{int64(5), 5, true},
		{float64(6.5), 6.5, true},
		{"x", 0, false},      // 非数字
		{nil, 0, false},      // nil
		{true, 0, false},     // 布尔
		{[]int{1}, 0, false}, // 切片
	}
	for _, c := range cases {
		got, ok := ToFloat(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ToFloat(%v)=(%v,%v)，期望 (%v,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

// TestToSlice 覆盖 []any、bson.A（primitive.A）与非数组类型。
func TestToSlice(t *testing.T) {
	if s, ok := ToSlice([]any{1, 2}); !ok || len(s) != 2 {
		t.Errorf("[]any 应转换成功: %v %v", s, ok)
	}
	if s, ok := ToSlice(bson.A{1, 2, 3}); !ok || len(s) != 3 {
		t.Errorf("bson.A 应转换成功: %v %v", s, ok)
	}
	if s, ok := ToSlice(primitive.A{1}); !ok || len(s) != 1 {
		t.Errorf("primitive.A 应转换成功: %v %v", s, ok)
	}
	if _, ok := ToSlice("not-slice"); ok {
		t.Error("字符串不应转换为切片")
	}
	if _, ok := ToSlice(nil); ok {
		t.Error("nil 不应转换为切片")
	}
}

// TestToMap 覆盖 map、bson.M、bson.D 与非文档类型。
func TestToMap(t *testing.T) {
	if m, ok := ToMap(map[string]any{"a": 1}); !ok || m["a"] != 1 {
		t.Errorf("map 应转换成功: %v %v", m, ok)
	}
	if m, ok := ToMap(bson.M{"b": 2}); !ok || m["b"] != 2 {
		t.Errorf("bson.M 应转换成功: %v %v", m, ok)
	}
	// bson.D 有序键值对转 map。
	m, ok := ToMap(bson.D{{Key: "c", Value: 3}, {Key: "d", Value: 4}})
	if !ok || m["c"] != 3 || m["d"] != 4 {
		t.Errorf("bson.D 应转换成功: %v %v", m, ok)
	}
	if _, ok := ToMap(42); ok {
		t.Error("数字不应转换为文档")
	}
	if _, ok := ToMap(nil); ok {
		t.Error("nil 不应转换为文档")
	}
}
