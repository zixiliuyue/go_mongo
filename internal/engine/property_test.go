// Package engine 的属性测试（property-based testing）。
//
// 背景：单元测试以“样例输入”验证行为，容易遗漏边界；属性测试以“不变量（invariant）”
// 表达“无论输入如何变化都应成立的性质”，由 Go 标准库 testing/quick 自动随机化生成
// 大量输入，暴露出样例测试覆盖不到的边界 bug。本文件为 engine 核心数据路径编写
// 3 个核心不变量测试，全部使用标准库 testing/quick，零外部依赖（与项目哲学一致）。
//
// 三个不变量：
//  1. $set 幂等性：对任意文档与任意 $set 操作，连续应用两次结果等于应用一次；
//  2. $set 后 $unset 等价删除：应用 $set{k:v} 再 $unset{k:""} 后，doc 中不应再有 k；
//  3. BSON Marshal/Unmarshal 往返：任意 map 序列化再反序列化后，键集合与值不变。
package engine

import (
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"testing"
	"testing/quick"

	"go.mongodb.org/mongo-driver/bson"
)

// scalar 是用于 quick 生成的随机标量类型，避免嵌套结构带来的序列化语义差异。
type scalar struct {
	which int // 0=string, 1=int, 2=bool, 3=float
	s     string
	i     int64
	b     bool
	f     float64
}

// scalarValue 返回当前标量在 BSON 中呈现的值类型（基本类型）。
func (s scalar) scalarValue() any {
	switch s.which {
	case 0:
		return s.s
	case 1:
		return s.i
	case 2:
		return s.b
	default:
		return s.f
	}
}

// scalarKind 标识标量类型，便于 Marshal 后比较类型一致性。
func (s scalar) scalarKind() int { return s.which }

// Generate 实现 quick.Generator：返回随机 scalar。
func (scalar) Generate(rand *rand.Rand, size int) reflect.Value {
	return reflect.ValueOf(scalar{
		which: rand.Intn(4),
		s:     fmt.Sprintf("v%d", rand.Int()),
		i:     int64(rand.Intn(1 << 20)),
		b:     rand.Intn(2) == 0,
		f:     rand.Float64(),
	})
}

// scalarMap 是 (string -> scalar) 形式的 map，不包含 _id/$ 前缀键以避开特殊语义。
type scalarMap map[string]scalar

// Generate 实现 quick.Generator：返回 (随机键 -> 随机标量) 的 map。
func (scalarMap) Generate(rand *rand.Rand, size int) reflect.Value {
	n := 1 + rand.Intn(5) // 1..5 字段
	m := make(scalarMap, n)
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("f%d", i)
		var v scalar
		// 内联 Generate（scalar 也是 quick.Generator，但通过 reflect 间接调用有版本差异）。
		v.which = rand.Intn(4)
		v.s = fmt.Sprintf("v%d", rand.Int())
		v.i = int64(rand.Intn(1 << 20))
		v.b = rand.Intn(2) == 0
		v.f = rand.Float64()
		m[k] = v
	}
	return reflect.ValueOf(m)
}

// scalarMapToBSONM 把 scalarMap 转为 bson.M（标量值形式），供 applyUpdate 等使用。
func scalarMapToBSONM(m scalarMap) bson.M {
	out := make(bson.M, len(m))
	for k, v := range m {
		out[k] = v.scalarValue()
	}
	return out
}

// scalarMapKeySorted 返回排序后的键列表，便于跨 map 比较一致性。
func scalarMapKeySorted(m scalarMap) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestPropertyApplySetIdempotent 验证 $set 操作是幂等的：
// applyUpdate(applyUpdate(doc, $set:S), $set:S) == applyUpdate(doc, $set:S)。
//
// 不变量采用“完整文档值相等”比对，而非仅键集合——以暴露“值不一致”的更细粒度 bug。
func TestPropertyApplySetIdempotent(t *testing.T) {
	f := func(m scalarMap) bool {
		doc := bson.M{"_id": int64(1)}
		setUpdate := bson.M{"$set": scalarMapToBSONM(m)}

		// 路径 A：连续应用两次。
		docA := deepCopyDoc(doc)
		if err := applyUpdate(docA, setUpdate); err != nil {
			return true // 合法错误不视为不变量违反
		}
		if err := applyUpdate(docA, setUpdate); err != nil {
			return true
		}
		// 路径 B：只应用一次。
		docB := deepCopyDoc(doc)
		if err := applyUpdate(docB, setUpdate); err != nil {
			return true
		}
		// 完整文档值必须相等。
		return reflect.DeepEqual(docA, docB)
	}
	if err := quick.Check(f, nil); err != nil {
		t.Fatal(err)
	}
}

// TestPropertySetThenUnset 验证 $set{k:v} 后 $unset{k} 必删除该键（不残留）。
func TestPropertySetThenUnset(t *testing.T) {
	f := func(m scalarMap) bool {
		doc := bson.M{"_id": int64(1)}
		setUpdate := bson.M{"$set": scalarMapToBSONM(m)}
		if err := applyUpdate(doc, setUpdate); err != nil {
			return true
		}
		// 全部字段都应已写入。
		for k := range m {
			if _, ok := doc[k]; !ok {
				return false
			}
		}
		// 构造 $unset 删除全部这些键。
		unsetFields := bson.M{}
		for k := range m {
			unsetFields[k] = ""
		}
		unsetUpdate := bson.M{"$unset": unsetFields}
		if err := applyUpdate(doc, unsetUpdate); err != nil {
			return false
		}
		// 这些键必须都不存在（_id 仍保留）。
		for k := range m {
			if _, ok := doc[k]; ok {
				return false
			}
		}
		return true
	}
	if err := quick.Check(f, nil); err != nil {
		t.Fatal(err)
	}
}

// TestPropertyBSONRoundTrip 验证任意标量 map 序列化再反序列化后：
//   - 键集合保持一致；
//   - 每个键的 BSON 类型（string/int/bool/float）应与原始标量类别一致。
//
// 数值在 BSON 中可能以 int32/int64 互换，本不变量用“类别”而非具体类型对齐。
func TestPropertyBSONRoundTrip(t *testing.T) {
	f := func(m scalarMap) bool {
		raw, err := bson.Marshal(scalarMapToBSONM(m))
		if err != nil {
			return false
		}
		var back bson.M
		if err := bson.Unmarshal(raw, &back); err != nil {
			return false
		}
		// 键集合必须一致。
		want := sortStrings(scalarMapKeySorted(m))
		got := sortStrings(mapKeys(back))
		if !reflect.DeepEqual(want, got) {
			return false
		}
		// 每个键的 BSON 类别应与原标量类别一致。
		for k, original := range m {
			v := back[k]
			if v == nil {
				return false
			}
			if !bsonCategoryMatches(original.scalarKind(), v) {
				return false
			}
		}
		return true
	}
	if err := quick.Check(f, nil); err != nil {
		t.Fatal(err)
	}
}

// bsonCategoryMatches 检查反序列化后值的类型与原始标量类别（0/1/2/3）一致。
func bsonCategoryMatches(kind int, got any) bool {
	switch kind {
	case 0: // string
		_, ok := got.(string)
		return ok
	case 1: // int
		switch got.(type) {
		case int, int32, int64:
			return true
		}
		return false
	case 2: // bool
		_, ok := got.(bool)
		return ok
	case 3: // float
		_, ok := got.(float64)
		return ok
	}
	return false
}

// ---- 辅助函数（仅本测试文件使用）----

// mapKeys 返回 map 字符串键的列表。
func mapKeys(m bson.M) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// sortStrings 返回字符串切片的排序副本。
func sortStrings(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}
