// Package engine 的索引选择器（index selector / 简化版查询优化器）。
//
// 职责：给定过滤条件（可选排序），在集合已有的二级索引中选择最优执行方案，
// 返回候选主键与命中的索引信息。选择顺序遵循“候选集越小越优”的朴素成本原则：
//
//	等值命中（O(1) 桶定位，候选最精确）
//	  > $in 命中（多个等值桶的并集）
//	  > 范围命中（有序结构 O(log n) 定位）
//	  > sort 命中（无过滤但可借索引顺序免排序）
//	  > 无索引（回退全表扫描）
//
// 该模块不做代价直方图统计，仅按上述启发式优先级选择，满足中小规模场景的性能目标。
package engine

import (
	"go.mongodb.org/mongo-driver/bson"
)

// planKind 表示索引选择器选中的执行方案类型，用于 explain 展示。
type planKind int

const (
	planNone     planKind = iota // 无可用索引
	planEquality                 // 等值命中
	planIn                       // $in 多值命中
	planRange                    // 范围命中
	planSort                     // 借索引顺序满足 sort（无过滤谓词）
)

// indexPlan 描述索引选择器产出的执行方案。
type indexPlan struct {
	kind      planKind   // 方案类型
	indexName string     // 命中的索引名
	indexKeys []IndexKey // 命中的索引字段定义
	keys      [][]byte   // 候选文档主键（已按需去重/排序）
	ordered   bool       // 候选主键是否已按索引顺序排列（供 sort 免排序）
}

// selectPlan 是索引选择器的统一入口，供带/不带排序的查询复用。
// sortFields 为 nil 时只按过滤条件选择；非 nil 时会在过滤无法命中索引时尝试 sort 命中。
func (m *indexManager) selectPlan(ns string, filter bson.M, sortFields []SortField) indexPlan {
	m.mu.RLock()
	defer m.mu.RUnlock()

	nsIdx := m.byNS[ns]
	if len(nsIdx) == 0 {
		return indexPlan{kind: planNone}
	}

	// 1) 等值命中：候选集最精确。
	for _, idx := range nsIdx {
		if vk, ok := buildLookupKey(idx, filter); ok {
			return indexPlan{
				kind:      planEquality,
				indexName: idx.name,
				indexKeys: idx.keys,
				keys:      bucketKeys(idx.buckets[vk]),
			}
		}
	}

	// 2) $in 命中：单字段索引 + {field: {$in: [...]}}。
	if p, ok := m.inPlan(nsIdx, filter); ok {
		return p
	}

	// 3) 范围命中：单字段索引 + 纯范围操作符。
	if p, ok := m.rangePlan(nsIdx, filter); ok {
		return p
	}

	// 3.5) 复合索引范围前缀命中：前缀字段等值 + 末位字段范围。
	if p, ok := m.compoundRangePlan(nsIdx, filter); ok {
		return p
	}

	// 4) sort 命中：过滤条件为空、且排序键匹配某单字段索引前缀时，借索引顺序免排序。
	if len(filter) == 0 && len(sortFields) > 0 {
		if p, ok := m.sortPlan(nsIdx, sortFields); ok {
			return p
		}
	}

	return indexPlan{kind: planNone}
}

// inPlan 尝试用单字段索引命中 {field: {$in: [...]}}，返回各值桶主键的并集。
func (m *indexManager) inPlan(nsIdx map[string]*index, filter bson.M) (indexPlan, bool) {
	for _, idx := range nsIdx {
		if !idx.isSingleField() {
			continue
		}
		field := idx.keys[0].Field
		values, ok := extractIn(filter[field])
		if !ok {
			continue
		}
		// 收集每个值对应桶的主键并集（去重）。
		seen := make(map[string]struct{})
		var keys [][]byte
		for _, v := range values {
			vk, err := bson.Marshal(bson.D{{Key: field, Value: v}})
			if err != nil {
				continue
			}
			for _, k := range idx.buckets[string(vk)] {
				if _, dup := seen[k]; dup {
					continue
				}
				seen[k] = struct{}{}
				keys = append(keys, []byte(k))
			}
		}
		return indexPlan{kind: planIn, indexName: idx.name, indexKeys: idx.keys, keys: keys}, true
	}
	return indexPlan{}, false
}

// rangePlan 尝试用单字段索引命中纯范围操作符，候选主键按索引升序排列。
func (m *indexManager) rangePlan(nsIdx map[string]*index, filter bson.M) (indexPlan, bool) {
	for _, idx := range nsIdx {
		if !idx.isSingleField() {
			continue
		}
		field := idx.keys[0].Field
		rb, ok := extractRange(filter[field])
		if !ok {
			continue
		}
		return indexPlan{
			kind:      planRange,
			indexName: idx.name,
			indexKeys: idx.keys,
			keys:      idx.collectRange(rb),
			ordered:   idx.keys[0].Order >= 0, // 索引升序时候选天然升序
		}, true
	}
	return indexPlan{}, false
}

// sortPlan 尝试借单字段索引的有序结构满足排序（无过滤谓词场景），返回按序排列的全部主键。
// 仅当排序为单字段且方向与索引一致（或相反可反转）时命中。
func (m *indexManager) sortPlan(nsIdx map[string]*index, sortFields []SortField) (indexPlan, bool) {
	if len(sortFields) != 1 {
		return indexPlan{}, false // 仅支持单字段排序命中
	}
	sf := sortFields[0]
	for _, idx := range nsIdx {
		if !idx.isSingleField() || idx.keys[0].Field != sf.Field {
			continue
		}
		entries := idx.sorted.iterateAll()
		// 索引默认升序存储；排序要求降序时反向遍历。
		var keys [][]byte
		if sf.Order >= 0 {
			for _, e := range entries {
				keys = appendDocKeys(keys, e.docKeys)
			}
		} else {
			for i := len(entries) - 1; i >= 0; i-- {
				keys = appendDocKeys(keys, entries[i].docKeys)
			}
		}
		return indexPlan{kind: planSort, indexName: idx.name, indexKeys: idx.keys, keys: keys, ordered: true}, true
	}
	return indexPlan{}, false
}

// extractIn 从字段过滤值中解析 $in 的值列表。
// 仅当过滤值恰为 {$in: [...]} 单操作符时命中。
func extractIn(v any) ([]any, bool) {
	m, ok := asBSONM(v)
	if !ok || len(m) != 1 {
		return nil, false
	}
	arg, ok := m["$in"]
	if !ok {
		return nil, false
	}
	arr, ok := toSlice(arg)
	if !ok {
		return nil, false
	}
	return arr, true
}

// bucketKeys 将桶内字符串主键列表转为 [][]byte。
func bucketKeys(bucket []string) [][]byte {
	keys := make([][]byte, 0, len(bucket))
	for _, k := range bucket {
		keys = append(keys, []byte(k))
	}
	return keys
}

// appendDocKeys 将一组字符串主键追加为 [][]byte。
func appendDocKeys(dst [][]byte, docKeys []string) [][]byte {
	for _, k := range docKeys {
		dst = append(dst, []byte(k))
	}
	return dst
}
