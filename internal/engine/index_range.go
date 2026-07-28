// Package engine 的二级索引范围查询（range index）支持。
//
// 背景：此前二级索引仅支持“等值命中”（{field: v} 或 {field: {$eq: v}}），
// 范围查询（$gt/$gte/$lt/$lte）一律回退全集合扫描。本文件为单字段索引补齐
// 范围命中能力：给定范围谓词，遍历该索引已有的“字段值 -> 文档主键”桶，解码
// 每个桶的索引值并按范围边界筛选，收集落在区间内的候选主键。
//
// 设计取舍（保持最小实现、复用既有结构）：
//   - 仅对单字段索引启用范围命中（复合索引的范围前缀匹配不在本次范围内）；
//   - 直接复用等值索引的 buckets（无需引入独立的有序结构）：候选集为“索引中
//     落在区间的全部文档主键”，其规模与命中区间的文档数成正比，通常远小于全表；
//   - 候选集是真值的超集即可——调用方仍会用 matcher 复核完整过滤条件，
//     因此这里对跨类型比较采取“宽松纳入、由复核收敛”的策略，保证结果正确。
package engine

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/query"
)

// rangeBound 描述单字段上的范围区间约束，由 $gt/$gte/$lt/$lte 组合而成。
type rangeBound struct {
	hasLo       bool // 是否有下界
	hasHi       bool // 是否有上界
	lo          any  // 下界值
	hi          any  // 上界值
	loInclusive bool // 下界是否闭区间（$gte 为 true，$gt 为 false）
	hiInclusive bool // 上界是否闭区间（$lte 为 true，$lt 为 false）
}

// extractRange 从字段过滤值中解析范围约束。
// 仅当过滤值是“纯范围操作符文档”（只含 $gt/$gte/$lt/$lte）且至少有一个边界时命中；
// 含任何其他操作符（如 $ne/$in）或等值字面量时返回 ok=false（不适用范围索引）。
func extractRange(v any) (rangeBound, bool) {
	m, ok := asBSONM(v)
	if !ok {
		return rangeBound{}, false
	}
	rb := rangeBound{}
	for op, arg := range m {
		switch op {
		case "$gt":
			rb.hasLo, rb.lo, rb.loInclusive = true, arg, false
		case "$gte":
			rb.hasLo, rb.lo, rb.loInclusive = true, arg, true
		case "$lt":
			rb.hasHi, rb.hi, rb.hiInclusive = true, arg, false
		case "$lte":
			rb.hasHi, rb.hi, rb.hiInclusive = true, arg, true
		default:
			// 出现非范围操作符：不适用范围索引。
			return rangeBound{}, false
		}
	}
	if !rb.hasLo && !rb.hasHi {
		return rangeBound{}, false
	}
	return rb, true
}

// contains 判断给定值是否落在范围区间内。
// 使用 query.CompareValues 的 BSON 排序规则；跨类型值可能被宽松纳入，
// 由调用方的 matcher 复核收敛（不影响最终结果正确性）。
func (rb rangeBound) contains(v any) bool {
	if rb.hasLo {
		c := query.CompareValues(v, rb.lo)
		if c < 0 || (c == 0 && !rb.loInclusive) {
			return false
		}
	}
	if rb.hasHi {
		c := query.CompareValues(v, rb.hi)
		if c > 0 || (c == 0 && !rb.hiInclusive) {
			return false
		}
	}
	return true
}

// decodeIndexValue 将桶键（bson.Marshal(bson.D{{field, value}}) 的字节串）
// 解码回其索引字段值，供范围比较使用。
func decodeIndexValue(bucketKey string) (any, bool) {
	var d bson.D
	if err := bson.Unmarshal([]byte(bucketKey), &d); err != nil || len(d) == 0 {
		return nil, false
	}
	return d[0].Value, true
}

// rangeLookup 尝试用某个单字段索引加速范围查询，返回候选文档主键与命中的索引。
// 命中条件：存在一个单字段索引，其字段在 filter 中被“纯范围操作符”约束。
func (m *indexManager) rangeLookup(ns string, filter bson.M) ([][]byte, string, []IndexKey, bool) {
	nsIdx := m.byNS[ns]
	if len(nsIdx) == 0 || len(filter) == 0 {
		return nil, "", nil, false
	}

	for _, idx := range nsIdx {
		if len(idx.keys) != 1 {
			continue // 仅单字段索引支持范围命中
		}
		field := idx.keys[0].Field
		rb, ok := extractRange(filter[field])
		if !ok {
			continue
		}
		keys := idx.collectRange(rb)
		return keys, idx.name, idx.keys, true
	}
	return nil, "", nil, false
}

// collectRange 遍历索引桶，收集索引值落在区间内的全部文档主键。
func (idx *index) collectRange(rb rangeBound) [][]byte {
	var keys [][]byte
	for bucketKey, docKeys := range idx.buckets {
		val, ok := decodeIndexValue(bucketKey)
		if !ok || !rb.contains(val) {
			continue
		}
		for _, k := range docKeys {
			keys = append(keys, []byte(k))
		}
	}
	return keys
}
