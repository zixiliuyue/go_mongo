// Package query 的新增查询操作符测试：$size / $all / $mod / $type / $elemMatch。
package query

import "testing"

// matches 编译过滤条件并对文档求值，返回是否匹配。
func matches(t *testing.T, filter map[string]any, doc map[string]any) bool {
	t.Helper()
	m, err := Compile(filter)
	if err != nil {
		t.Fatalf("编译过滤条件失败: %v", err)
	}
	return m.Match(doc)
}

// TestSizeOperator 验证 $size 匹配数组长度。
func TestSizeOperator(t *testing.T) {
	doc := map[string]any{"tags": []any{"a", "b", "c"}}
	if !matches(t, map[string]any{"tags": map[string]any{"$size": 3}}, doc) {
		t.Error("$size:3 应匹配长度 3 的数组")
	}
	if matches(t, map[string]any{"tags": map[string]any{"$size": 2}}, doc) {
		t.Error("$size:2 不应匹配长度 3 的数组")
	}
	// 非数组字段不匹配。
	if matches(t, map[string]any{"n": map[string]any{"$size": 1}}, map[string]any{"n": 5}) {
		t.Error("$size 不应匹配非数组字段")
	}
}

// TestAllOperator 验证 $all 要求包含全部元素。
func TestAllOperator(t *testing.T) {
	doc := map[string]any{"tags": []any{"go", "db", "test"}}
	if !matches(t, map[string]any{"tags": map[string]any{"$all": []any{"go", "db"}}}, doc) {
		t.Error("$all 应匹配包含全部元素的数组")
	}
	if matches(t, map[string]any{"tags": map[string]any{"$all": []any{"go", "rust"}}}, doc) {
		t.Error("$all 不应匹配缺少元素的数组")
	}
}

// TestModOperator 验证 $mod 取模匹配。
func TestModOperator(t *testing.T) {
	if !matches(t, map[string]any{"n": map[string]any{"$mod": []any{4, 0}}}, map[string]any{"n": 8}) {
		t.Error("8 % 4 == 0 应匹配")
	}
	if matches(t, map[string]any{"n": map[string]any{"$mod": []any{4, 0}}}, map[string]any{"n": 9}) {
		t.Error("9 % 4 != 0 不应匹配")
	}
	// 非法 $mod 参数应编译报错。
	if _, err := Compile(map[string]any{"n": map[string]any{"$mod": []any{0, 0}}}); err == nil {
		t.Error("除数为 0 应报错")
	}
}

// TestTypeOperator 验证 $type 类型别名匹配。
func TestTypeOperator(t *testing.T) {
	if !matches(t, map[string]any{"s": map[string]any{"$type": "string"}}, map[string]any{"s": "x"}) {
		t.Error("字符串字段应匹配 $type:string")
	}
	if !matches(t, map[string]any{"n": map[string]any{"$type": "double"}}, map[string]any{"n": 3.14}) {
		t.Error("数字字段应匹配 $type:double")
	}
	if matches(t, map[string]any{"s": map[string]any{"$type": "bool"}}, map[string]any{"s": "x"}) {
		t.Error("字符串字段不应匹配 $type:bool")
	}
}

// TestElemMatchOperators 验证 $elemMatch 对元素施加操作符。
func TestElemMatchOperators(t *testing.T) {
	doc := map[string]any{"scores": []any{40, 75, 90}}
	// 存在元素同时 >50 且 <80（75 命中）。
	filter := map[string]any{"scores": map[string]any{
		"$elemMatch": map[string]any{"$gt": 50, "$lt": 80},
	}}
	if !matches(t, filter, doc) {
		t.Error("$elemMatch 应匹配存在满足区间的元素")
	}
	// 不存在同时 >95 的元素。
	filter2 := map[string]any{"scores": map[string]any{
		"$elemMatch": map[string]any{"$gt": 95},
	}}
	if matches(t, filter2, doc) {
		t.Error("$elemMatch 不应匹配无满足元素的数组")
	}
}

// TestElemMatchSubDoc 验证 $elemMatch 对子文档元素施加字段条件。
func TestElemMatchSubDoc(t *testing.T) {
	doc := map[string]any{"items": []any{
		map[string]any{"name": "a", "qty": 5},
		map[string]any{"name": "b", "qty": 20},
	}}
	filter := map[string]any{"items": map[string]any{
		"$elemMatch": map[string]any{"name": "b", "qty": map[string]any{"$gte": 10}},
	}}
	if !matches(t, filter, doc) {
		t.Error("$elemMatch 应匹配满足子文档条件的元素")
	}
}
