// Package engine 的聚合 $group 阶段与累加器实现。
//
// $group 按 _id 表达式将文档分组，并对每组应用累加器计算聚合值。
// 语义与 MongoDB 对齐（简化版）：
//   - _id 可为 null（全部归为一组）、字段引用字符串（形如 "$field"）或常量；
//   - 累加器支持 $sum / $avg / $min / $max / $first / $last / $push；
//   - 累加器实参同样支持字段引用 "$field"、常量，以及 $sum:1 的计数写法；
//   - 分组输出文档形如 {_id: <groupKey>, <field>: <accumResult>, ...}，
//     并按首次出现顺序稳定输出，保证结果可预期。
package engine

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/query"
)

// accumulator 描述 $group 中一个输出字段的累加规则。
type accumulator struct {
	field string // 输出字段名
	op    string // 累加器操作符，如 $sum
	arg   any    // 累加器实参（字段引用/常量）
}

// groupBucket 表示一个分组桶，累积该组内的中间状态。
type groupBucket struct {
	key    any             // 分组键（_id 的求值结果）
	values map[string]any  // 各输出字段的当前累积值
	counts map[string]int  // 各输出字段的计数（供 $avg 求平均）
	seen   map[string]bool // 各输出字段是否已写入过（供 $first/$min/$max 初始化）
}

// stageGroup 实现 $group 阶段。
func stageGroup(docs []bson.M, spec any) ([]bson.M, error) {
	specM, ok := asBSONM(spec)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$group 的参数必须是文档")
	}
	idExpr, ok := specM["_id"]
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$group 必须包含 _id")
	}

	// 解析累加器定义（_id 之外的字段）。
	accums, err := parseAccumulators(specM)
	if err != nil {
		return nil, err
	}

	// 按分组键聚合，保持分组首次出现顺序。
	order := make([]string, 0)
	buckets := make(map[string]*groupBucket)

	for _, doc := range docs {
		key := evalGroupID(doc, idExpr)
		gk := groupKeyString(key)

		b, exists := buckets[gk]
		if !exists {
			b = &groupBucket{
				key:    key,
				values: make(map[string]any),
				counts: make(map[string]int),
				seen:   make(map[string]bool),
			}
			buckets[gk] = b
			order = append(order, gk)
		}
		for _, a := range accums {
			if err := accumulate(b, a, doc); err != nil {
				return nil, err
			}
		}
	}

	return buildGroupOutput(order, buckets, accums), nil
}

// parseAccumulators 从 $group 规格中解析所有累加器定义。
func parseAccumulators(specM bson.M) ([]accumulator, error) {
	accums := make([]accumulator, 0, len(specM))
	for field, val := range specM {
		if field == "_id" {
			continue
		}
		accDoc, ok := asBSONM(val)
		if !ok || len(accDoc) != 1 {
			return nil, errs.Newf(errs.CodeBadValue, "$group 字段 %s 必须是单操作符累加器文档", field)
		}
		for op, arg := range accDoc {
			accums = append(accums, accumulator{field: field, op: op, arg: arg})
		}
	}
	return accums, nil
}

// buildGroupOutput 按分组出现顺序生成输出文档，并对 $avg 做最终求平均。
func buildGroupOutput(order []string, buckets map[string]*groupBucket, accums []accumulator) []bson.M {
	out := make([]bson.M, 0, len(order))
	for _, gk := range order {
		b := buckets[gk]
		doc := bson.M{"_id": b.key}
		for _, a := range accums {
			v := b.values[a.field]
			// $avg 收尾：累积和除以计数。
			if a.op == "$avg" {
				if cnt := b.counts[a.field]; cnt > 0 {
					sum, _ := toNumber(v)
					v = sum / float64(cnt)
				} else {
					v = nil
				}
			}
			doc[a.field] = v
		}
		out = append(out, doc)
	}
	return out
}

// evalGroupID 计算分组键：支持字段引用 "$field"、null 与常量。
func evalGroupID(doc bson.M, idExpr any) any {
	return evalExpr(doc, idExpr)
}

// evalExpr 求值聚合表达式：字符串以 "$" 开头视为字段引用，否则视为常量。
func evalExpr(doc bson.M, expr any) any {
	if s, ok := expr.(string); ok && len(s) > 1 && s[0] == '$' {
		if v, found := resolvePath(doc, s[1:]); found {
			return v
		}
		return nil
	}
	return expr
}

// groupKeyString 将分组键归一化为可作为 map 键的字符串。
// 复用查询层的比较能力无法直接生成字符串键，这里对常见标量做稳定编码。
func groupKeyString(key any) string {
	// 用 BSON 编码保证不同类型/值产生不同的稳定键。
	raw, err := bson.Marshal(bson.M{"k": key})
	if err != nil {
		return "\x00invalid"
	}
	return string(raw)
}

// accumulate 将单个文档并入某个累加器的中间状态。
func accumulate(b *groupBucket, a accumulator, doc bson.M) error {
	switch a.op {
	case "$sum":
		return accumSum(b, a, doc)
	case "$avg":
		return accumAvg(b, a, doc)
	case "$min":
		accumMinMax(b, a, doc, true)
		return nil
	case "$max":
		accumMinMax(b, a, doc, false)
		return nil
	case "$first":
		if !b.seen[a.field] {
			b.values[a.field] = evalExpr(doc, a.arg)
			b.seen[a.field] = true
		}
		return nil
	case "$last":
		b.values[a.field] = evalExpr(doc, a.arg)
		return nil
	case "$push":
		accumPush(b, a, doc)
		return nil
	default:
		return errs.Newf(errs.CodeBadValue, "不支持的累加器: %s", a.op)
	}
}

// accumSum 累加数值和；非数值实参贡献 0（$sum:1 常用于计数）。
func accumSum(b *groupBucket, a accumulator, doc bson.M) error {
	cur, _ := toNumber(b.values[a.field])
	add, _ := toNumber(evalExpr(doc, a.arg))
	b.values[a.field] = cur + add
	return nil
}

// accumAvg 累加和与计数，最终由 buildGroupOutput 求平均。
func accumAvg(b *groupBucket, a accumulator, doc bson.M) error {
	v := evalExpr(doc, a.arg)
	n, ok := toNumber(v)
	if !ok {
		return nil // 非数值跳过，不计入平均
	}
	cur, _ := toNumber(b.values[a.field])
	b.values[a.field] = cur + n
	b.counts[a.field]++
	return nil
}

// accumMinMax 维护该字段的最小/最大值，min=true 求最小值。
func accumMinMax(b *groupBucket, a accumulator, doc bson.M, min bool) {
	v := evalExpr(doc, a.arg)
	if !b.seen[a.field] {
		b.values[a.field] = v
		b.seen[a.field] = true
		return
	}
	cmp := query.CompareValues(v, b.values[a.field])
	if (min && cmp < 0) || (!min && cmp > 0) {
		b.values[a.field] = v
	}
}

// accumPush 将实参求值结果追加到该字段的数组。
func accumPush(b *groupBucket, a accumulator, doc bson.M) {
	v := evalExpr(doc, a.arg)
	cur, ok := b.values[a.field].([]any)
	if !ok {
		cur = []any{}
	}
	b.values[a.field] = append(cur, v)
}
