// Package query 的匹配器实现，是查询引擎的核心。
//
// 它将 MongoDB 风格的查询过滤文档（filter）编译为可复用的匹配器，
// 支持以下能力：
//   - 比较操作符：$eq $ne $gt $gte $lt $lte
//   - 集合操作符：$in $nin
//   - 逻辑操作符：$and $or $nor $not
//   - 其他常用：$exists $regex
//   - 隐式相等：{field: value} 等价于 {field: {$eq: value}}
//
// 设计上先“编译”过滤文档为条件树（一次解析多次复用），再对文档求值，
// 避免每次匹配都重新解析 filter，提升批量查询性能。
package query

import (
	"regexp"

	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/gomongo/godb/internal/errs"
)

// Matcher 是编译后的查询条件，可对任意文档执行匹配。
type Matcher struct {
	root condition // 条件树根节点
}

// condition 是条件树节点的统一接口，match 返回文档是否满足该条件。
type condition interface {
	match(doc any) bool
}

// Compile 将过滤文档编译为 Matcher。空过滤文档表示匹配所有文档。
func Compile(filter map[string]any) (*Matcher, error) {
	cond, err := compileDocument(filter)
	if err != nil {
		return nil, err
	}
	return &Matcher{root: cond}, nil
}

// Match 判断给定文档是否满足查询条件。
func (m *Matcher) Match(doc any) bool {
	return m.root.match(doc)
}

// compileDocument 编译一个过滤文档：文档内的多个字段之间是隐式 AND 关系。
func compileDocument(filter map[string]any) (condition, error) {
	conds := make([]condition, 0, len(filter))

	for key, val := range filter {
		// 以 $ 开头的键是顶层逻辑操作符。
		if len(key) > 0 && key[0] == '$' {
			c, err := compileLogical(key, val)
			if err != nil {
				return nil, err
			}
			conds = append(conds, c)
			continue
		}

		// 普通字段：编译该字段上的条件。
		c, err := compileFieldCondition(key, val)
		if err != nil {
			return nil, err
		}
		conds = append(conds, c)
	}

	return &andCond{conds: conds}, nil
}

// compileLogical 编译顶层逻辑操作符 $and / $or / $nor。
func compileLogical(op string, val any) (condition, error) {
	switch op {
	case "$and", "$or", "$nor":
		arr, ok := toSlice(val)
		if !ok {
			return nil, errs.Newf(errs.CodeBadValue, "%s 操作符的值必须是数组", op)
		}
		subs := make([]condition, 0, len(arr))
		for _, item := range arr {
			m, ok := toMap(item)
			if !ok {
				return nil, errs.Newf(errs.CodeBadValue, "%s 数组元素必须是文档", op)
			}
			c, err := compileDocument(m)
			if err != nil {
				return nil, err
			}
			subs = append(subs, c)
		}
		return &logicalCond{op: op, subs: subs}, nil
	default:
		return nil, errs.Newf(errs.CodeBadValue, "不支持的顶层操作符: %s", op)
	}
}

// compileFieldCondition 编译某个字段上的条件。
// 若值是包含操作符键（$开头）的文档，则逐个编译操作符；
// 否则视为隐式相等匹配。
func compileFieldCondition(field string, val any) (condition, error) {
	m, isDoc := toMap(val)
	if isDoc && hasOperatorKey(m) {
		return compileOperators(field, m)
	}
	// 隐式相等：{field: value}
	return newFieldCond(field, &eqOp{expected: val}), nil
}

// hasOperatorKey 判断文档是否包含以 $ 开头的键，用于区分“操作符文档”与“字面文档”。
func hasOperatorKey(m map[string]any) bool {
	for k := range m {
		if len(k) > 0 && k[0] == '$' {
			return true
		}
	}
	return false
}

// compileOperators 编译某字段上的一组操作符，操作符之间为 AND 关系。
func compileOperators(field string, ops map[string]any) (condition, error) {
	conds := make([]condition, 0, len(ops))
	for op, arg := range ops {
		o, err := buildOperator(op, arg, field)
		if err != nil {
			return nil, err
		}
		conds = append(conds, o)
	}
	return &andCond{conds: conds}, nil
}

// newFieldCond 构造字段操作符条件，并预切分字段路径缓存到 parts（性能优化）。
func newFieldCond(field string, op valueOp) *fieldCond {
	return &fieldCond{field: field, parts: splitPath(field), op: op}
}

// buildOperator 根据操作符名称构建对应的字段条件。
func buildOperator(op string, arg any, field string) (condition, error) {
	switch op {
	case "$eq":
		return newFieldCond(field, &eqOp{expected: arg}), nil
	case "$ne":
		return newFieldCond(field, &neOp{expected: arg}), nil
	case "$gt":
		return newFieldCond(field, &cmpOp{expected: arg, want: []int{1}}), nil
	case "$gte":
		return newFieldCond(field, &cmpOp{expected: arg, want: []int{0, 1}}), nil
	case "$lt":
		return newFieldCond(field, &cmpOp{expected: arg, want: []int{-1}}), nil
	case "$lte":
		return newFieldCond(field, &cmpOp{expected: arg, want: []int{-1, 0}}), nil
	case "$in":
		return buildInOp(field, arg, false)
	case "$nin":
		return buildInOp(field, arg, true)
	case "$exists":
		b, ok := arg.(bool)
		if !ok {
			return nil, errs.New(errs.CodeBadValue, "$exists 的值必须是布尔类型")
		}
		return &existsCond{field: field, parts: splitPath(field), want: b}, nil
	case "$regex":
		return buildRegexOp(field, arg)
	case "$size":
		return buildSizeOp(field, arg)
	case "$all":
		return buildAllOp(field, arg)
	case "$mod":
		return buildModOp(field, arg)
	case "$type":
		return buildTypeOp(field, arg)
	case "$elemMatch":
		return buildElemMatchOp(field, arg)
	case "$not":
		// $not 对字段上的子操作符文档取反。
		sub, ok := toMap(arg)
		if !ok {
			return nil, errs.New(errs.CodeBadValue, "$not 的值必须是操作符文档")
		}
		inner, err := compileOperators(field, sub)
		if err != nil {
			return nil, err
		}
		return &notCond{sub: inner}, nil
	default:
		return nil, errs.Newf(errs.CodeBadValue, "不支持的操作符: %s", op)
	}
}

// buildInOp 构建 $in / $nin 操作符，negate 为 true 时表示 $nin。
func buildInOp(field string, arg any, negate bool) (condition, error) {
	arr, ok := toSlice(arg)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$in/$nin 的值必须是数组")
	}
	return newFieldCond(field, &inOp{values: arr, negate: negate}), nil
}

// buildRegexOp 构建 $regex 正则匹配操作符。
func buildRegexOp(field string, arg any) (condition, error) {
	var pattern string
	switch v := arg.(type) {
	case string:
		pattern = v
	case primitive.Regex:
		pattern = v.Pattern
	default:
		return nil, errs.New(errs.CodeBadValue, "$regex 的值必须是字符串或正则")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeBadValue, "非法的正则表达式")
	}
	return newFieldCond(field, &regexOp{re: re}), nil
}

// buildSizeOp 构建 $size：匹配“字段是数组且长度恰为 n”的文档。
func buildSizeOp(field string, arg any) (condition, error) {
	n, ok := toInt(arg)
	if !ok || n < 0 {
		return nil, errs.New(errs.CodeBadValue, "$size 的值必须是非负整数")
	}
	return &sizeCond{field: field, parts: splitPath(field), size: n}, nil
}

// buildAllOp 构建 $all：匹配“字段数组包含给定数组的全部元素”的文档。
func buildAllOp(field string, arg any) (condition, error) {
	arr, ok := toSlice(arg)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$all 的值必须是数组")
	}
	return &allCondField{field: field, parts: splitPath(field), values: arr}, nil
}

// buildModOp 构建 $mod：匹配“字段值 % divisor == remainder”的文档。
// 参数形如 [divisor, remainder]。
func buildModOp(field string, arg any) (condition, error) {
	arr, ok := toSlice(arg)
	if !ok || len(arr) != 2 {
		return nil, errs.New(errs.CodeBadValue, "$mod 的值必须是 [divisor, remainder] 两元素数组")
	}
	divisor, ok1 := toFloat(arr[0])
	remainder, ok2 := toFloat(arr[1])
	if !ok1 || !ok2 || divisor == 0 {
		return nil, errs.New(errs.CodeBadValue, "$mod 的除数与余数必须是数字且除数非零")
	}
	return newFieldCond(field, &modOp{divisor: divisor, remainder: remainder}), nil
}

// buildTypeOp 构建 $type：匹配“字段值的 BSON 类型别名等于给定类型”的文档。
func buildTypeOp(field string, arg any) (condition, error) {
	name, ok := arg.(string)
	if !ok || name == "" {
		return nil, errs.New(errs.CodeBadValue, "$type 的值必须是非空类型别名字符串")
	}
	return newFieldCond(field, &typeOp{typeName: name}), nil
}

// buildElemMatchOp 构建 $elemMatch：匹配“字段数组中存在某元素满足子条件”的文档。
func buildElemMatchOp(field string, arg any) (condition, error) {
	sub, ok := toMap(arg)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$elemMatch 的值必须是文档")
	}
	// 两种子条件形态：
	//   - 操作符文档 {$gt:1,$lt:5}：对每个数组元素“自身”施加值操作符；
	//   - 字段条件文档 {a:1, b:{$gt:2}}：把每个数组元素当作子文档施加字段条件。
	if hasOperatorKey(sub) {
		ops, err := buildElemValueOps(sub)
		if err != nil {
			return nil, err
		}
		return &elemMatchCond{field: field, parts: splitPath(field), elemOps: ops}, nil
	}
	inner, err := compileDocument(sub)
	if err != nil {
		return nil, err
	}
	return &elemMatchCond{field: field, parts: splitPath(field), subDoc: inner}, nil
}

// buildElemValueOps 将 $elemMatch 的操作符子文档编译为一组直接作用于元素值的操作符。
// 复用 buildOperator（以空字段名）产出的 fieldCond，提取其内部 valueOp。
func buildElemValueOps(sub map[string]any) ([]valueOp, error) {
	ops := make([]valueOp, 0, len(sub))
	for op, arg := range sub {
		c, err := buildOperator(op, arg, "")
		if err != nil {
			return nil, err
		}
		fc, ok := c.(*fieldCond)
		if !ok {
			return nil, errs.Newf(errs.CodeBadValue, "$elemMatch 暂不支持的元素操作符: %s", op)
		}
		ops = append(ops, fc.op)
	}
	return ops, nil
}

// toInt 尝试将常见数字类型转换为 int。
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}
