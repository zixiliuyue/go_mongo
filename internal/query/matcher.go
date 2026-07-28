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
	return &fieldCond{field: field, op: &eqOp{expected: val}}, nil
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

// buildOperator 根据操作符名称构建对应的字段条件。
func buildOperator(op string, arg any, field string) (condition, error) {
	switch op {
	case "$eq":
		return &fieldCond{field: field, op: &eqOp{expected: arg}}, nil
	case "$ne":
		return &fieldCond{field: field, op: &neOp{expected: arg}}, nil
	case "$gt":
		return &fieldCond{field: field, op: &cmpOp{expected: arg, want: []int{1}}}, nil
	case "$gte":
		return &fieldCond{field: field, op: &cmpOp{expected: arg, want: []int{0, 1}}}, nil
	case "$lt":
		return &fieldCond{field: field, op: &cmpOp{expected: arg, want: []int{-1}}}, nil
	case "$lte":
		return &fieldCond{field: field, op: &cmpOp{expected: arg, want: []int{-1, 0}}}, nil
	case "$in":
		return buildInOp(field, arg, false)
	case "$nin":
		return buildInOp(field, arg, true)
	case "$exists":
		b, ok := arg.(bool)
		if !ok {
			return nil, errs.New(errs.CodeBadValue, "$exists 的值必须是布尔类型")
		}
		return &existsCond{field: field, want: b}, nil
	case "$regex":
		return buildRegexOp(field, arg)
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
	return &fieldCond{field: field, op: &inOp{values: arr, negate: negate}}, nil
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
	return &fieldCond{field: field, op: &regexOp{re: re}}, nil
}
