// Package query 的路径预切分优化单元测试。
//
// 验证 splitPath / resolveFieldParts 的正确性，以及“编译期预切分 + 每文档复用”
// 与直接按字符串解析在各类路径（普通/嵌套/数组穿越/缺失/空路径）下结果一致。
package query

import (
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestSplitPath 覆盖普通、嵌套与空路径的切分。
func TestSplitPath(t *testing.T) {
	if got := splitPath("a"); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("单段路径切分错误: %v", got)
	}
	if got := splitPath("a.b.c"); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("嵌套路径切分错误: %v", got)
	}
	if got := splitPath(""); got != nil {
		t.Errorf("空路径应返回 nil，实际 %v", got)
	}
}

// TestResolveFieldPartsEquivalence 验证预切分解析与整串解析结果一致。
func TestResolveFieldParts(t *testing.T) {
	doc := bson.M{
		"a": bson.M{"b": bson.M{"c": 42}},
		"arr": bson.A{
			bson.M{"x": 1},
			bson.M{"x": 2},
		},
		"top": "v",
	}
	cases := []string{"top", "a.b.c", "arr.x", "missing", "a.b.missing"}
	for _, path := range cases {
		want, wok := resolveField(doc, path)
		got, gok := resolveFieldParts(doc, splitPath(path))
		if wok != gok || !reflect.DeepEqual(want, got) {
			t.Errorf("路径 %q 预切分结果不一致: want=(%v,%v) got=(%v,%v)", path, want, wok, got, gok)
		}
	}
}

// TestCompiledMatcherNestedPath 验证编译后的匹配器对嵌套路径与数组路径匹配正确。
func TestCompiledMatcherNestedPath(t *testing.T) {
	m, err := Compile(map[string]any{"a.b.c": map[string]any{"$gte": 10}})
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	if !m.Match(bson.M{"a": bson.M{"b": bson.M{"c": 15}}}) {
		t.Error("嵌套路径应匹配 15>=10")
	}
	if m.Match(bson.M{"a": bson.M{"b": bson.M{"c": 5}}}) {
		t.Error("嵌套路径不应匹配 5>=10")
	}
	// 字段缺失不匹配。
	if m.Match(bson.M{"a": bson.M{"b": bson.M{"d": 15}}}) {
		t.Error("缺失字段不应匹配")
	}
}

// TestCompiledMatcherArrayTraversal 验证数组穿越路径匹配（MongoDB 数组字段语义）。
func TestCompiledMatcherArrayTraversal(t *testing.T) {
	m, _ := Compile(map[string]any{"items.price": map[string]any{"$lt": 100}})
	doc := bson.M{"items": bson.A{
		bson.M{"price": 200},
		bson.M{"price": 50}, // 命中
	}}
	if !m.Match(doc) {
		t.Error("数组中任一元素满足即应匹配")
	}
}

// TestCompiledMatcherExistsAndSize 验证 $exists / $size 经预切分路径仍正确。
func TestCompiledMatcherExistsAndSize(t *testing.T) {
	mExists, _ := Compile(map[string]any{"a.b": map[string]any{"$exists": true}})
	if !mExists.Match(bson.M{"a": bson.M{"b": 1}}) {
		t.Error("$exists 应命中存在的嵌套字段")
	}
	if mExists.Match(bson.M{"a": bson.M{"c": 1}}) {
		t.Error("$exists 不应命中缺失字段")
	}

	mSize, _ := Compile(map[string]any{"tags": map[string]any{"$size": 2}})
	if !mSize.Match(bson.M{"tags": bson.A{"x", "y"}}) {
		t.Error("$size 应命中长度为 2 的数组")
	}
	if mSize.Match(bson.M{"tags": bson.A{"x"}}) {
		t.Error("$size 不应命中长度为 1 的数组")
	}
}
