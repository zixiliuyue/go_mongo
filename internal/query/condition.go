// Package query 的条件节点与操作符实现。
//
// 条件树由两类节点组成：
//   - 组合节点：andCond / logicalCond / notCond，负责组织子条件的逻辑关系；
//   - 字段节点：fieldCond / existsCond，负责在具体字段上应用操作符。
//
// 操作符（valueOp）只关注“单个值”是否满足条件，
// 由 fieldCond 负责从文档中解析字段（含数组展开）并逐值调用操作符。
package query

import "regexp"

// ---------------- 组合条件节点 ----------------

// andCond 表示多个子条件的逻辑与，全部满足才匹配。空子条件视为匹配所有。
type andCond struct {
	conds []condition
}

func (c *andCond) match(doc any) bool {
	for _, cond := range c.conds {
		if !cond.match(doc) {
			return false // 提前返回：任一子条件不满足即失败
		}
	}
	return true
}

// logicalCond 表示 $and / $or / $nor 三种逻辑操作符。
type logicalCond struct {
	op   string
	subs []condition
}

func (c *logicalCond) match(doc any) bool {
	switch c.op {
	case "$and":
		for _, s := range c.subs {
			if !s.match(doc) {
				return false
			}
		}
		return true
	case "$or":
		for _, s := range c.subs {
			if s.match(doc) {
				return true
			}
		}
		return false
	case "$nor":
		// $nor：所有子条件都不满足才匹配。
		for _, s := range c.subs {
			if s.match(doc) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// notCond 对子条件取反。
type notCond struct {
	sub condition
}

func (c *notCond) match(doc any) bool {
	return !c.sub.match(doc)
}

// ---------------- 字段条件节点 ----------------

// fieldCond 在指定字段上应用一个值操作符。
// 会解析字段路径（可能因数组展开出多个候选值），任一候选值满足即匹配。
//
// parts 是 field 的预切分路径段，在编译期计算一次并缓存，避免每次匹配（每文档）
// 重复执行 strings.Split，是批量查询的性能关键优化。
type fieldCond struct {
	field string
	parts []string
	op    valueOp
}

func (c *fieldCond) match(doc any) bool {
	values, found := resolveFieldParts(doc, c.parts)
	if !found {
		// 字段不存在时，交由操作符决定（如 $ne / $nin 对缺失字段应视为匹配）。
		return c.op.matchMissing()
	}
	for _, v := range values {
		// 直接匹配该值。
		if c.op.match(v) {
			return true
		}
		// MongoDB 语义：对数组字段，值本身或任一元素满足即匹配。
		if arr, ok := toSlice(v); ok {
			for _, elem := range arr {
				if c.op.match(elem) {
					return true
				}
			}
		}
	}
	return false
}

// existsCond 实现 $exists，判断字段是否存在。
type existsCond struct {
	field string
	parts []string
	want  bool
}

func (c *existsCond) match(doc any) bool {
	_, found := resolveFieldParts(doc, c.parts)
	return found == c.want
}

// ---------------- 值操作符 ----------------

// valueOp 表示作用于单个值的操作符。
//   - match:        字段存在时，判断值是否满足；
//   - matchMissing: 字段缺失时的默认行为。
type valueOp interface {
	match(v any) bool
	matchMissing() bool
}

// eqOp 实现 $eq 与隐式相等。
type eqOp struct{ expected any }

func (o *eqOp) match(v any) bool { return equalValue(v, o.expected) }
func (o *eqOp) matchMissing() bool {
	// 仅当期望值本身为 nil 时，缺失字段才视为相等。
	return o.expected == nil
}

// neOp 实现 $ne。
type neOp struct{ expected any }

func (o *neOp) match(v any) bool   { return !equalValue(v, o.expected) }
func (o *neOp) matchMissing() bool { return o.expected != nil } // 字段缺失时，只要期望值非 nil 即“不等”

// cmpOp 实现 $gt/$gte/$lt/$lte。want 列出可接受的 compare 结果集合。
type cmpOp struct {
	expected any
	want     []int
}

func (o *cmpOp) match(v any) bool {
	// 仅当类型可比较（同类）时才有意义；compare 已处理跨类型顺序。
	// MongoDB 中比较操作符只匹配与期望值“同类型”的值。
	if typeOrder(v) != typeOrder(o.expected) {
		return false
	}
	result := compare(v, o.expected)
	for _, w := range o.want {
		if result == w {
			return true
		}
	}
	return false
}
func (o *cmpOp) matchMissing() bool { return false }

// inOp 实现 $in / $nin。negate 为 true 时是 $nin。
type inOp struct {
	values []any
	negate bool
}

func (o *inOp) match(v any) bool {
	found := false
	for _, cand := range o.values {
		if equalValue(v, cand) {
			found = true
			break
		}
	}
	if o.negate {
		return !found
	}
	return found
}
func (o *inOp) matchMissing() bool {
	// $nin 对缺失字段视为匹配；$in 则不匹配。
	return o.negate
}

// regexOp 实现 $regex，仅对字符串值生效。
type regexOp struct{ re *regexp.Regexp }

func (o *regexOp) match(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	return o.re.MatchString(s)
}
func (o *regexOp) matchMissing() bool { return false }

// modOp 实现 $mod：字段（数字）对 divisor 取模等于 remainder。
type modOp struct {
	divisor   float64
	remainder float64
}

func (o *modOp) match(v any) bool {
	f, ok := toFloat(v)
	if !ok {
		return false
	}
	// 以整数取模语义比较（MongoDB $mod 按整除处理）。
	return int64(f)%int64(o.divisor) == int64(o.remainder)
}
func (o *modOp) matchMissing() bool { return false }

// typeOp 实现 $type：判断值的 BSON 类型别名是否匹配。
type typeOp struct{ typeName string }

func (o *typeOp) match(v any) bool { return bsonTypeName(v) == o.typeName }
func (o *typeOp) matchMissing() bool {
	// 缺失字段等价于 null；仅当查询 null 类型时匹配。
	return o.typeName == "null"
}

// ---------------- 数组结构条件节点 ----------------

// sizeCond 实现 $size：字段必须是数组且长度恰为 size。
type sizeCond struct {
	field string
	parts []string
	size  int
}

func (c *sizeCond) match(doc any) bool {
	values, found := resolveFieldParts(doc, c.parts)
	if !found {
		return false
	}
	for _, v := range values {
		if arr, ok := toSlice(v); ok && len(arr) == c.size {
			return true
		}
	}
	return false
}

// allCondField 实现 $all：字段数组必须包含 values 中的每一个元素。
type allCondField struct {
	field  string
	parts  []string
	values []any
}

func (c *allCondField) match(doc any) bool {
	values, found := resolveFieldParts(doc, c.parts)
	if !found {
		return false
	}
	// 收集字段上的所有候选元素（数组展开为元素集合，标量视为单元素）。
	var candidates []any
	for _, v := range values {
		if arr, ok := toSlice(v); ok {
			candidates = append(candidates, arr...)
		} else {
			candidates = append(candidates, v)
		}
	}
	// values 中的每个目标都必须在候选集合中出现。
	for _, target := range c.values {
		hit := false
		for _, cand := range candidates {
			if equalValue(cand, target) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

// elemMatchCond 实现 $elemMatch：字段数组中至少存在一个元素满足子条件。
// elemOps 非空时对元素“自身”施加值操作符（形如 {$gt:1}）；
// subDoc 非空时把元素当作子文档施加字段条件（形如 {a:1,b:{$gt:2}}）。
type elemMatchCond struct {
	field   string
	parts   []string
	elemOps []valueOp
	subDoc  condition
}

func (c *elemMatchCond) match(doc any) bool {
	values, found := resolveFieldParts(doc, c.parts)
	if !found {
		return false
	}
	for _, v := range values {
		arr, ok := toSlice(v)
		if !ok {
			continue
		}
		for _, elem := range arr {
			if c.elemMatches(elem) {
				return true
			}
		}
	}
	return false
}

// elemMatches 判断单个数组元素是否满足 $elemMatch 子条件。
func (c *elemMatchCond) elemMatches(elem any) bool {
	if c.subDoc != nil {
		return c.subDoc.match(elem)
	}
	for _, op := range c.elemOps {
		if !op.match(elem) {
			return false
		}
	}
	return len(c.elemOps) > 0
}
