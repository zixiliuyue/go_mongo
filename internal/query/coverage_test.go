package query

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestDateTimeCompare 覆盖时间类型的比较（cmpInt64 路径）。
func TestDateTimeCompare(t *testing.T) {
	early := primitive.NewDateTimeFromTime(time.Unix(1000, 0))
	late := primitive.NewDateTimeFromTime(time.Unix(2000, 0))
	doc := map[string]any{"ts": late}
	if !compileMatch(t, map[string]any{"ts": map[string]any{"$gt": early}}, doc) {
		t.Error("期望时间 $gt 命中")
	}
	if compare(early, late) != -1 {
		t.Error("期望 early < late")
	}
}

// TestNeMissingField 覆盖 $ne 对缺失字段的行为。
func TestNeMissingField(t *testing.T) {
	doc := map[string]any{"a": 1}
	// 缺失字段 b != 非nil 值，应视为匹配。
	if !compileMatch(t, map[string]any{"b": map[string]any{"$ne": 5}}, doc) {
		t.Error("期望缺失字段 $ne 命中")
	}
}

// TestEqNullMissing 覆盖 $eq nil 对缺失字段视为匹配。
func TestEqNullMissing(t *testing.T) {
	doc := map[string]any{"a": 1}
	if !compileMatch(t, map[string]any{"b": nil}, doc) {
		t.Error("期望缺失字段等于 nil 命中")
	}
}

// TestCmpMissingField 覆盖比较操作符对缺失字段返回 false。
func TestCmpMissingField(t *testing.T) {
	doc := map[string]any{"a": 1}
	if compileMatch(t, map[string]any{"b": map[string]any{"$gt": 0}}, doc) {
		t.Error("期望缺失字段 $gt 不命中")
	}
}

// TestInMissingField 覆盖 $in 对缺失字段返回 false。
func TestInMissingField(t *testing.T) {
	doc := map[string]any{"a": 1}
	if compileMatch(t, map[string]any{"b": map[string]any{"$in": []any{1, 2}}}, doc) {
		t.Error("期望缺失字段 $in 不命中")
	}
}

// TestRegexMissingAndNonString 覆盖 $regex 对缺失字段与非字符串值返回 false。
func TestRegexMissingAndNonString(t *testing.T) {
	doc := map[string]any{"n": 123}
	if compileMatch(t, map[string]any{"missing": map[string]any{"$regex": "x"}}, doc) {
		t.Error("期望缺失字段 $regex 不命中")
	}
	if compileMatch(t, map[string]any{"n": map[string]any{"$regex": "x"}}, doc) {
		t.Error("期望非字符串 $regex 不命中")
	}
}

// TestBsonDDocument 覆盖 primitive.D 文档在取值中的转换。
func TestBsonDDocument(t *testing.T) {
	doc := primitive.D{{Key: "name", Value: "alice"}}
	m, err := Compile(map[string]any{"name": "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Match(doc) {
		t.Error("期望 primitive.D 文档匹配成功")
	}
}

// TestPrimitiveArray 覆盖 primitive.A 数组展开匹配。
func TestPrimitiveArray(t *testing.T) {
	doc := map[string]any{"tags": primitive.A{"go", "db"}}
	if !compileMatch(t, map[string]any{"tags": "go"}, doc) {
		t.Error("期望 primitive.A 数组元素匹配成功")
	}
}

// TestNotOnComparison 覆盖 $not 与比较操作符组合。
func TestNotOnComparison(t *testing.T) {
	doc := map[string]any{"age": 10}
	if !compileMatch(t, map[string]any{"age": map[string]any{"$not": map[string]any{"$gte": 18}}}, doc) {
		t.Error("期望 $not $gte 命中")
	}
}

// TestExistsError 覆盖 $exists 非布尔与 $not 非文档的错误路径。
func TestExistsError(t *testing.T) {
	if _, err := Compile(map[string]any{"a": map[string]any{"$exists": "yes"}}); err == nil {
		t.Error("期望 $exists 非布尔报错")
	}
	if _, err := Compile(map[string]any{"a": map[string]any{"$not": 1}}); err == nil {
		t.Error("期望 $not 非文档报错")
	}
	if _, err := Compile(map[string]any{"$and": []any{1}}); err == nil {
		t.Error("期望 $and 元素非文档报错")
	}
}

// TestFloatIntCompare 覆盖不同数字类型（int64/float64）的比较。
func TestFloatIntCompare(t *testing.T) {
	doc := map[string]any{"x": int64(100)}
	if !compileMatch(t, map[string]any{"x": map[string]any{"$gt": 99.5}}, doc) {
		t.Error("期望 int64 与 float64 混合比较命中")
	}
}

// TestCmpInt 覆盖 cmpInt 的 a>b 分支。
func TestCmpInt(t *testing.T) {
	if got := cmpInt(5, 3); got != 1 {
		t.Errorf("cmpInt(5,3) = %d, 期望 1", got)
	}
	if got := cmpInt(3, 3); got != 0 {
		t.Errorf("cmpInt(3,3) = %d, 期望 0", got)
	}
}

// TestCmpBool 覆盖 cmpBool 的相等与大于分支。
func TestCmpBool(t *testing.T) {
	if got := cmpBool(true, true); got != 0 {
		t.Errorf("cmpBool(true,true) = %d, 期望 0", got)
	}
	if got := cmpBool(false, false); got != 0 {
		t.Errorf("cmpBool(false,false) = %d, 期望 0", got)
	}
	if got := cmpBool(true, false); got != 1 {
		t.Errorf("cmpBool(true,false) = %d, 期望 1", got)
	}
}

// TestBuildRegexOpWithPrimitiveRegex 覆盖 buildRegexOp 的 primitive.Regex 分支。
func TestBuildRegexOpWithPrimitiveRegex(t *testing.T) {
	doc := map[string]any{"name": "alice"}
	if !compileMatch(t, map[string]any{"name": map[string]any{"$regex": primitive.Regex{Pattern: "^ali"}}}, doc) {
		t.Error("期望 primitive.Regex $regex 命中")
	}
}
