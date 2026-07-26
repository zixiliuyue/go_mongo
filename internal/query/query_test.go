package query

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// compileMatch 是测试辅助：编译过滤条件并对文档执行匹配。
func compileMatch(t *testing.T, filter map[string]any, doc map[string]any) bool {
	t.Helper()
	m, err := Compile(filter)
	if err != nil {
		t.Fatalf("编译过滤条件失败: %v", err)
	}
	return m.Match(doc)
}

// TestImplicitEqual 验证隐式相等匹配。
func TestImplicitEqual(t *testing.T) {
	doc := map[string]any{"name": "alice", "age": 30}
	if !compileMatch(t, map[string]any{"name": "alice"}, doc) {
		t.Error("期望隐式相等匹配成功")
	}
	if compileMatch(t, map[string]any{"name": "bob"}, doc) {
		t.Error("期望隐式相等匹配失败")
	}
}

// TestComparisonOperators 覆盖 $eq/$ne/$gt/$gte/$lt/$lte。
func TestComparisonOperators(t *testing.T) {
	doc := map[string]any{"age": 30}
	cases := []struct {
		name   string
		filter map[string]any
		want   bool
	}{
		{"$eq 命中", map[string]any{"age": map[string]any{"$eq": 30}}, true},
		{"$eq 未命中", map[string]any{"age": map[string]any{"$eq": 31}}, false},
		{"$ne 命中", map[string]any{"age": map[string]any{"$ne": 31}}, true},
		{"$gt 命中", map[string]any{"age": map[string]any{"$gt": 20}}, true},
		{"$gt 未命中", map[string]any{"age": map[string]any{"$gt": 30}}, false},
		{"$gte 边界", map[string]any{"age": map[string]any{"$gte": 30}}, true},
		{"$lt 命中", map[string]any{"age": map[string]any{"$lt": 40}}, true},
		{"$lte 边界", map[string]any{"age": map[string]any{"$lte": 30}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := compileMatch(t, c.filter, doc); got != c.want {
				t.Errorf("结果=%v 期望=%v", got, c.want)
			}
		})
	}
}

// TestInNinOperators 覆盖 $in / $nin。
func TestInNinOperators(t *testing.T) {
	doc := map[string]any{"status": "active"}
	if !compileMatch(t, map[string]any{"status": map[string]any{"$in": []any{"active", "pending"}}}, doc) {
		t.Error("期望 $in 命中")
	}
	if compileMatch(t, map[string]any{"status": map[string]any{"$in": []any{"deleted"}}}, doc) {
		t.Error("期望 $in 未命中")
	}
	if !compileMatch(t, map[string]any{"status": map[string]any{"$nin": []any{"deleted"}}}, doc) {
		t.Error("期望 $nin 命中")
	}
	// 缺失字段：$nin 应视为匹配。
	if !compileMatch(t, map[string]any{"missing": map[string]any{"$nin": []any{1, 2}}}, doc) {
		t.Error("期望缺失字段 $nin 命中")
	}
}

// TestLogicalOperators 覆盖 $and / $or / $nor / $not。
func TestLogicalOperators(t *testing.T) {
	doc := map[string]any{"age": 30, "name": "alice"}

	andFilter := map[string]any{"$and": []any{
		map[string]any{"age": map[string]any{"$gte": 18}},
		map[string]any{"name": "alice"},
	}}
	if !compileMatch(t, andFilter, doc) {
		t.Error("期望 $and 命中")
	}

	orFilter := map[string]any{"$or": []any{
		map[string]any{"name": "bob"},
		map[string]any{"age": 30},
	}}
	if !compileMatch(t, orFilter, doc) {
		t.Error("期望 $or 命中")
	}

	norFilter := map[string]any{"$nor": []any{
		map[string]any{"name": "bob"},
	}}
	if !compileMatch(t, norFilter, doc) {
		t.Error("期望 $nor 命中")
	}

	notFilter := map[string]any{"age": map[string]any{"$not": map[string]any{"$gt": 40}}}
	if !compileMatch(t, notFilter, doc) {
		t.Error("期望 $not 命中")
	}
}

// TestExistsAndRegex 覆盖 $exists 与 $regex。
func TestExistsAndRegex(t *testing.T) {
	doc := map[string]any{"name": "alice", "email": "alice@example.com"}
	if !compileMatch(t, map[string]any{"name": map[string]any{"$exists": true}}, doc) {
		t.Error("期望 $exists:true 命中")
	}
	if !compileMatch(t, map[string]any{"phone": map[string]any{"$exists": false}}, doc) {
		t.Error("期望 $exists:false 命中")
	}
	if !compileMatch(t, map[string]any{"email": map[string]any{"$regex": "^alice@"}}, doc) {
		t.Error("期望 $regex 命中")
	}
}

// TestNestedFieldPath 验证点号路径与数组展开匹配。
func TestNestedFieldPath(t *testing.T) {
	doc := map[string]any{
		"user": map[string]any{"profile": map[string]any{"city": "北京"}},
		"tags": []any{
			map[string]any{"key": "a"},
			map[string]any{"key": "b"},
		},
	}
	if !compileMatch(t, map[string]any{"user.profile.city": "北京"}, doc) {
		t.Error("期望嵌套路径命中")
	}
	if !compileMatch(t, map[string]any{"tags.key": "b"}, doc) {
		t.Error("期望数组展开路径命中")
	}
}

// TestCompileError 验证非法过滤条件返回错误。
func TestCompileError(t *testing.T) {
	if _, err := Compile(map[string]any{"a": map[string]any{"$in": 1}}); err == nil {
		t.Error("期望 $in 非数组时报错")
	}
	if _, err := Compile(map[string]any{"a": map[string]any{"$unknown": 1}}); err == nil {
		t.Error("期望未知操作符报错")
	}
	if _, err := Compile(map[string]any{"$or": 1}); err == nil {
		t.Error("期望 $or 非数组时报错")
	}
	if _, err := Compile(map[string]any{"a": map[string]any{"$regex": "["}}); err == nil {
		t.Error("期望非法正则报错")
	}
}

// TestCompareTypes 验证跨类型比较与 ObjectID/时间等类型的比较。
func TestCompareTypes(t *testing.T) {
	oid1 := primitive.NewObjectID()
	// 相同 ObjectID 相等。
	if compare(oid1, oid1) != 0 {
		t.Error("期望相同 ObjectID 相等")
	}
	// 数字与字符串跨类型：数字类型序号更小。
	if compare(1, "a") >= 0 {
		t.Error("期望数字小于字符串")
	}
	// 布尔比较。
	if compare(false, true) != -1 {
		t.Error("期望 false < true")
	}
}

// TestEqualValueArrayAndDoc 验证数组与文档的相等判断。
func TestEqualValueArrayAndDoc(t *testing.T) {
	if !equalValue([]any{1, 2}, []any{1, 2}) {
		t.Error("期望相同数组相等")
	}
	if equalValue([]any{1, 2}, []any{1, 3}) {
		t.Error("期望不同数组不相等")
	}
	if !equalValue(map[string]any{"a": 1}, map[string]any{"a": 1}) {
		t.Error("期望相同文档相等")
	}
}
