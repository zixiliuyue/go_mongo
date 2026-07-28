// Package engine 的聚合表达式（aggregation expression）求值器。
//
// 聚合表达式用于 $project 的表达式投影（以及可扩展到其他阶段）。表达式语法与
// MongoDB 对齐（子集）：
//   - 字段引用：字符串 "$field" 或 "$a.b.c"（点号嵌套路径）取文档字段值；
//   - 字面量：数字、布尔、非 $ 前缀字符串、以及 $literal 显式字面量；
//   - 算术：$add / $subtract / $multiply / $divide / $mod；
//   - 字符串：$concat / $toUpper / $toLower / $strLenCP；
//   - 比较：$eq / $ne / $gt / $gte / $lt / $lte（返回布尔）；
//   - 逻辑：$and / $or / $not；
//   - 条件：$cond（三元）/ $ifNull；
//   - 数组：$size。
//
// 求值失败（类型不匹配、参数个数错误等）返回明确错误；字段缺失按 MongoDB 语义
// 通常求值为 nil（缺失），由具体运算决定后续行为。
package engine

import (
	"strings"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/query"
)

// stageAddFields 实现 $addFields / $set：对每个文档按规格求值表达式，
// 将结果字段“合并”进原文档（保留原有其他字段），已存在字段则被覆盖。
// 与 $project 的区别在于：$addFields 不裁剪未列出的字段。
func stageAddFields(docs []bson.M, spec any) ([]bson.M, error) {
	specM, ok := asBSONM(spec)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$addFields 的参数必须是文档")
	}
	if len(specM) == 0 {
		return nil, errs.New(errs.CodeBadValue, "$addFields 规格不能为空")
	}

	out := make([]bson.M, len(docs))
	for i, doc := range docs {
		merged := deepCopyDoc(doc)
		for field, exprSpec := range specM {
			val, err := evalAggExpr(doc, exprSpec)
			if err != nil {
				return nil, err
			}
			merged[field] = val
		}
		out[i] = merged
	}
	return out, nil
}

// stageProjectExpr 执行表达式投影：对每个文档按投影规格逐字段求值，生成新文档。
//
// 规格中每个字段的值可为：
//   - 1/true：保留原字段（等价于 "$field" 引用）；
//   - 0/false：仅对 _id 生效，表示排除 _id；
//   - "$path"：字段引用；
//   - {$op: ...}：聚合表达式；
//   - 嵌套文档：递归求值为子文档。
//
// _id 默认保留，除非显式 {_id: 0}。
func stageProjectExpr(docs []bson.M, spec bson.M) ([]bson.M, error) {
	keepID := true
	if v, ok := spec["_id"]; ok {
		keepID = projectionValueTruthy(v)
	}

	out := make([]bson.M, len(docs))
	for i, doc := range docs {
		result := bson.M{}
		for field, exprSpec := range spec {
			if field == "_id" {
				continue // _id 统一在最后处理
			}
			val, include, err := projectField(doc, exprSpec)
			if err != nil {
				return nil, err
			}
			if include {
				result[field] = val
			}
		}
		// 处理 _id：默认保留原值。
		if keepID {
			if id, ok := doc["_id"]; ok {
				result["_id"] = id
			}
		}
		out[i] = result
	}
	return out, nil
}

// projectField 计算 $project 中单个字段的投影结果。
// 返回 (值, 是否包含该字段, 错误)。
func projectField(doc bson.M, exprSpec any) (any, bool, error) {
	switch v := exprSpec.(type) {
	case bool:
		// true 保留原字段；false 排除。
		return nil, v, nil
	case int, int32, int64, float64:
		// 非零保留（等价于包含），零排除。
		return nil, projectionValueTruthy(v), nil
	default:
		// 表达式：求值后总是包含。
		val, err := evalAggExpr(doc, exprSpec)
		if err != nil {
			return nil, false, err
		}
		return val, true, nil
	}
}

// evalAggExpr 求值一个聚合表达式，返回结果值。
func evalAggExpr(doc bson.M, expr any) (any, error) {
	switch e := expr.(type) {
	case string:
		// "$field" 视为字段引用；否则为字符串字面量。
		if fieldRef, ok := parseFieldRef(e); ok {
			v, _ := resolvePath(doc, fieldRef)
			return v, nil
		}
		return e, nil
	case bson.M:
		return evalOperatorExpr(doc, e)
	case bson.D:
		m := make(bson.M, len(e))
		for _, el := range e {
			m[el.Key] = el.Value
		}
		return evalOperatorExpr(doc, m)
	default:
		// 数字、布尔、nil 等字面量原样返回。
		return expr, nil
	}
}

// parseFieldRef 解析字段引用："$field" -> ("field", true)。
// "$$" 开头的系统变量与非 $ 前缀字符串返回 ok=false。
func parseFieldRef(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' || s[1] == '$' {
		return "", false
	}
	return s[1:], true
}

// evalOperatorExpr 求值形如 {$op: args} 或嵌套子文档的表达式。
func evalOperatorExpr(doc bson.M, m bson.M) (any, error) {
	// $literal：原样返回其参数，不做任何解析。
	if lit, ok := m["$literal"]; ok && len(m) == 1 {
		return lit, nil
	}

	// 找出唯一的 $ 前缀操作符键。
	op, hasOp := singleOperatorKey(m)
	if hasOp {
		if len(m) != 1 {
			return nil, errs.Newf(errs.CodeBadValue, "表达式操作符 %s 不能与其他字段混用", op)
		}
		return evalOperator(doc, op, m[op])
	}

	// 无操作符：视为构造子文档，逐字段递归求值。
	out := make(bson.M, len(m))
	for k, v := range m {
		val, err := evalAggExpr(doc, v)
		if err != nil {
			return nil, err
		}
		out[k] = val
	}
	return out, nil
}

// singleOperatorKey 若文档存在以 $ 开头的键则返回其一（用于识别操作符表达式）。
func singleOperatorKey(m bson.M) (string, bool) {
	for k := range m {
		if len(k) > 0 && k[0] == '$' {
			return k, true
		}
	}
	return "", false
}

// evalOperator 根据操作符名分发到具体实现。
func evalOperator(doc bson.M, op string, arg any) (any, error) {
	switch op {
	case "$add", "$subtract", "$multiply", "$divide", "$mod":
		return evalArithmetic(doc, op, arg)
	case "$concat", "$toUpper", "$toLower", "$strLenCP":
		return evalString(doc, op, arg)
	case "$eq", "$ne", "$gt", "$gte", "$lt", "$lte":
		return evalComparison(doc, op, arg)
	case "$and", "$or", "$not":
		return evalLogical(doc, op, arg)
	case "$cond":
		return evalCond(doc, arg)
	case "$ifNull":
		return evalIfNull(doc, arg)
	case "$size":
		return evalSize(doc, arg)
	default:
		return nil, errs.Newf(errs.CodeBadValue, "不支持的聚合表达式操作符: %s", op)
	}
}

// evalArgs 将参数求值为切片：数组参数逐元素求值；单值包装为单元素切片。
func evalArgs(doc bson.M, arg any) ([]any, error) {
	if arr, ok := toSlice(arg); ok {
		out := make([]any, len(arr))
		for i, item := range arr {
			v, err := evalAggExpr(doc, item)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	v, err := evalAggExpr(doc, arg)
	if err != nil {
		return nil, err
	}
	return []any{v}, nil
}

// evalArithmetic 求值算术表达式。$subtract/$divide/$mod 需要恰好 2 个操作数。
func evalArithmetic(doc bson.M, op string, arg any) (any, error) {
	args, err := evalArgs(doc, arg)
	if err != nil {
		return nil, err
	}
	nums := make([]float64, len(args))
	for i, a := range args {
		n, ok := toNumber(a)
		if !ok {
			return nil, errs.Newf(errs.CodeTypeMismatch, "%s 的操作数必须是数字，实际为 %T", op, a)
		}
		nums[i] = n
	}

	switch op {
	case "$add":
		sum := 0.0
		for _, n := range nums {
			sum += n
		}
		return sum, nil
	case "$multiply":
		prod := 1.0
		for _, n := range nums {
			prod *= n
		}
		return prod, nil
	case "$subtract":
		if len(nums) != 2 {
			return nil, errs.New(errs.CodeBadValue, "$subtract 需要恰好 2 个操作数")
		}
		return nums[0] - nums[1], nil
	case "$divide":
		if len(nums) != 2 {
			return nil, errs.New(errs.CodeBadValue, "$divide 需要恰好 2 个操作数")
		}
		if nums[1] == 0 {
			return nil, errs.New(errs.CodeBadValue, "$divide 除数不能为 0")
		}
		return nums[0] / nums[1], nil
	case "$mod":
		if len(nums) != 2 {
			return nil, errs.New(errs.CodeBadValue, "$mod 需要恰好 2 个操作数")
		}
		if nums[1] == 0 {
			return nil, errs.New(errs.CodeBadValue, "$mod 除数不能为 0")
		}
		return float64(int64(nums[0]) % int64(nums[1])), nil
	default:
		return nil, errs.Newf(errs.CodeBadValue, "未知算术操作符: %s", op)
	}
}

// evalString 求值字符串表达式。
func evalString(doc bson.M, op string, arg any) (any, error) {
	args, err := evalArgs(doc, arg)
	if err != nil {
		return nil, err
	}

	switch op {
	case "$concat":
		var sb strings.Builder
		for _, a := range args {
			s, ok := a.(string)
			if !ok {
				return nil, errs.Newf(errs.CodeTypeMismatch, "$concat 的操作数必须是字符串，实际为 %T", a)
			}
			sb.WriteString(s)
		}
		return sb.String(), nil
	case "$toUpper", "$toLower", "$strLenCP":
		if len(args) != 1 {
			return nil, errs.Newf(errs.CodeBadValue, "%s 需要恰好 1 个操作数", op)
		}
		s, ok := args[0].(string)
		if !ok {
			return nil, errs.Newf(errs.CodeTypeMismatch, "%s 的操作数必须是字符串，实际为 %T", op, args[0])
		}
		switch op {
		case "$toUpper":
			return strings.ToUpper(s), nil
		case "$toLower":
			return strings.ToLower(s), nil
		default: // $strLenCP：按 Unicode 码点计数
			return int32(len([]rune(s))), nil
		}
	default:
		return nil, errs.Newf(errs.CodeBadValue, "未知字符串操作符: %s", op)
	}
}

// evalComparison 求值比较表达式，返回布尔。需要恰好 2 个操作数。
func evalComparison(doc bson.M, op string, arg any) (any, error) {
	args, err := evalArgs(doc, arg)
	if err != nil {
		return nil, err
	}
	if len(args) != 2 {
		return nil, errs.Newf(errs.CodeBadValue, "%s 需要恰好 2 个操作数", op)
	}
	cmp := query.CompareValues(args[0], args[1])
	switch op {
	case "$eq":
		return cmp == 0, nil
	case "$ne":
		return cmp != 0, nil
	case "$gt":
		return cmp > 0, nil
	case "$gte":
		return cmp >= 0, nil
	case "$lt":
		return cmp < 0, nil
	case "$lte":
		return cmp <= 0, nil
	default:
		return nil, errs.Newf(errs.CodeBadValue, "未知比较操作符: %s", op)
	}
}

// evalLogical 求值逻辑表达式。$and/$or 接受数组，$not 接受单值。
func evalLogical(doc bson.M, op string, arg any) (any, error) {
	if op == "$not" {
		args, err := evalArgs(doc, arg)
		if err != nil {
			return nil, err
		}
		if len(args) != 1 {
			return nil, errs.New(errs.CodeBadValue, "$not 需要恰好 1 个操作数")
		}
		return !truthy(args[0]), nil
	}

	args, err := evalArgs(doc, arg)
	if err != nil {
		return nil, err
	}
	switch op {
	case "$and":
		for _, a := range args {
			if !truthy(a) {
				return false, nil
			}
		}
		return true, nil
	case "$or":
		for _, a := range args {
			if truthy(a) {
				return true, nil
			}
		}
		return false, nil
	default:
		return nil, errs.Newf(errs.CodeBadValue, "未知逻辑操作符: %s", op)
	}
}

// evalCond 求值 $cond 三元条件。支持数组形式 [ifExpr, thenExpr, elseExpr]
// 与文档形式 {if:..., then:..., else:...}。
func evalCond(doc bson.M, arg any) (any, error) {
	var ifExpr, thenExpr, elseExpr any
	switch a := arg.(type) {
	case bson.A:
		if len(a) != 3 {
			return nil, errs.New(errs.CodeBadValue, "$cond 数组形式需要恰好 3 个元素")
		}
		ifExpr, thenExpr, elseExpr = a[0], a[1], a[2]
	case []any:
		if len(a) != 3 {
			return nil, errs.New(errs.CodeBadValue, "$cond 数组形式需要恰好 3 个元素")
		}
		ifExpr, thenExpr, elseExpr = a[0], a[1], a[2]
	default:
		m, ok := asBSONM(arg)
		if !ok {
			return nil, errs.New(errs.CodeBadValue, "$cond 参数必须是数组或文档")
		}
		ifExpr, thenExpr, elseExpr = m["if"], m["then"], m["else"]
		if ifExpr == nil || thenExpr == nil || elseExpr == nil {
			return nil, errs.New(errs.CodeBadValue, "$cond 文档形式需要 if/then/else 三个字段")
		}
	}

	cond, err := evalAggExpr(doc, ifExpr)
	if err != nil {
		return nil, err
	}
	if truthy(cond) {
		return evalAggExpr(doc, thenExpr)
	}
	return evalAggExpr(doc, elseExpr)
}

// evalIfNull 求值 $ifNull：第一个非 null 表达式的值，否则取替代值。
// 形如 [expr, replacement]。
func evalIfNull(doc bson.M, arg any) (any, error) {
	arr, ok := toSlice(arg)
	if !ok || len(arr) != 2 {
		return nil, errs.New(errs.CodeBadValue, "$ifNull 需要恰好 2 个操作数")
	}
	v, err := evalAggExpr(doc, arr[0])
	if err != nil {
		return nil, err
	}
	if v != nil {
		return v, nil
	}
	return evalAggExpr(doc, arr[1])
}

// evalSize 求值 $size：返回数组长度。参数须求值为数组。
func evalSize(doc bson.M, arg any) (any, error) {
	v, err := evalAggExpr(doc, arg)
	if err != nil {
		return nil, err
	}
	arr, ok := toSlice(v)
	if !ok {
		return nil, errs.Newf(errs.CodeTypeMismatch, "$size 的操作数必须是数组，实际为 %T", v)
	}
	return int32(len(arr)), nil
}

// truthy 判定聚合表达式结果的真值性，语义与 MongoDB 一致：
// false / null / 0 / 缺失 视为假，其余为真。
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	default:
		return true
	}
}
