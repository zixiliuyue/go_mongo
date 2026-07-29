// Package engine 的复合索引“范围前缀命中”（compound index range-prefix）支持。
//
// 背景与动机：
//
//	此前复合索引仅支持“全字段等值命中”（buildLookupKey，要求 filter 为索引
//	所有字段都提供等值约束）；一旦末位字段是范围谓词（$gt/$gte/$lt/$lte），
//	查询就整体退化为全集合扫描。这是 README“已知限制”中明确标注的差距。
//
// 本文件补齐该能力：当 filter 为复合索引的“前缀字段”提供等值约束，且为“末位
// 字段”提供范围约束时，遍历该复合索引的桶（每个桶键是索引字段值元组的 BSON
// 编码），解码元组值后按“前缀等值 + 末位范围”筛选，收集落在区间内的候选主键。
//
// 设计取舍（与既有 index_range.go 的思路一致，保持最小实现）：
//   - 候选集是真值的超集即可——调用方仍会用 matcher 复核完整过滤条件，
//     因此对跨类型比较采取“宽松纳入、由复核收敛”的策略，保证结果正确；
//   - 候选规模与“索引中命中前缀且落在区间”的文档数成正比，通常远小于全表；
//   - 复杂度为 O(桶数)：遍历并解码全部桶，未引入独立的多维有序结构（保持简单）。
package engine

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/query"
)

// compoundRangePlan 尝试用复合索引命中“前缀等值 + 末位范围”的查询。
//
// 命中条件（缺一不可）：
//   - 索引为复合索引（字段数 >= 2）；
//   - filter 为索引的前 n-1 个字段（前缀）逐一提供等值约束（字面量或 {$eq: v}）；
//   - filter 为索引的第 n 个字段（末位）提供纯范围约束（$gt/$gte/$lt/$lte）。
//
// 返回候选主键切片与是否命中。命中时候选集为“前缀等值且末位落在区间”的全部文档主键。
func (m *indexManager) compoundRangePlan(nsIdx map[string]*index, filter bson.M) (indexPlan, bool) {
	for _, idx := range nsIdx {
		// 仅复合索引参与（单字段范围由 rangePlan 处理）。
		if len(idx.keys) < 2 {
			continue
		}
		keys, ok := idx.collectCompoundRange(filter)
		if !ok {
			continue
		}
		return indexPlan{
			kind:      planRange,
			indexName: idx.name,
			indexKeys: idx.keys,
			keys:      keys,
		}, true
	}
	return indexPlan{}, false
}

// collectCompoundRange 在单个复合索引上执行“前缀等值 + 末位范围”匹配，
// 返回命中的候选主键；不满足命中条件时返回 ok=false。
func (idx *index) collectCompoundRange(filter bson.M) ([][]byte, bool) {
	n := len(idx.keys)

	// 解析前缀字段的等值约束。
	prefixVals := make([]any, n-1)
	for i := 0; i < n-1; i++ {
		v, ok := equalityValue(filter[idx.keys[i].Field])
		if !ok {
			return nil, false // 前缀未全部提供等值约束：不命中
		}
		prefixVals[i] = v
	}

	// 解析末位字段的范围约束。
	rb, ok := extractRange(filter[idx.keys[n-1].Field])
	if !ok {
		return nil, false // 末位不是纯范围谓词：不命中
	}

	// 遍历桶，解码元组值，按“前缀等值 + 末位范围”筛选候选主键。
	var out [][]byte
	for bucketKey, docKeys := range idx.buckets {
		vals, decodeOK := decodeTupleValues(bucketKey, idx.keys)
		if !decodeOK {
			continue
		}
		if !prefixEqual(vals, prefixVals) {
			continue
		}
		if !rb.contains(vals[n-1]) {
			continue
		}
		for _, k := range docKeys {
			out = append(out, []byte(k))
		}
	}
	return out, true
}

// decodeTupleValues 将桶键（索引字段值元组的 BSON 编码）解码为按索引字段顺序
// 排列的值切片。解码失败或字段缺失时返回 ok=false。
func decodeTupleValues(bucketKey string, keys []IndexKey) ([]any, bool) {
	var d bson.D
	if err := bson.Unmarshal([]byte(bucketKey), &d); err != nil {
		return nil, false
	}
	// 建立“字段名 -> 值”映射，兼容元组编码顺序。
	byField := make(map[string]any, len(d))
	for _, e := range d {
		byField[e.Key] = e.Value
	}
	vals := make([]any, len(keys))
	for i, k := range keys {
		v, ok := byField[k.Field]
		if !ok {
			return nil, false
		}
		vals[i] = v
	}
	return vals, true
}

// prefixEqual 判断元组前缀值是否与给定等值约束逐一相等（复用 BSON 排序比较）。
func prefixEqual(tupleVals, prefixVals []any) bool {
	for i, want := range prefixVals {
		if query.CompareValues(tupleVals[i], want) != 0 {
			return false
		}
	}
	return true
}
