// Package engine 的有序索引条目列表，为单字段索引提供 O(log n) 范围查询。
//
// 背景：此前范围查询遍历整个 bucket 映射（O(k)，k = 桶数），且无法按序输出。
// 本文件为单字段索引维护一个按值排序的条目列表，使范围查询可降为
// O(log n) 定位 + O(m) 收集（m = 区间内桶数），并为 sort 免排序提供索引顺序迭代。
package engine

import (
	"sort"

	"github.com/gomongo/godb/internal/query"
)

// sortedEntry 是排序条目列表中的单条记录：一个索引字段值及其对应的文档主键集合。
type sortedEntry struct {
	value   any      // 解码后的索引字段值
	docKeys []string // 与该值对应的文档存储 key 列表
}

// sortedEntries 管理单字段索引的有序值列表。
type sortedEntries struct {
	field   string
	entries []sortedEntry
}

// newSortedEntries 创建一个空的排序条目列表。
func newSortedEntries(field string) *sortedEntries {
	return &sortedEntries{field: field}
}

// len 返回排序条目数（不同的索引值数）。
func (se *sortedEntries) len() int {
	return len(se.entries)
}

// insert 将 (value, docKey) 插入排序列表。若 value 已存在则追加 docKey。
// 使用二分查找定位插入位置，保持列表按 query.CompareValues 升序排列。
func (se *sortedEntries) insert(value any, docKey string) {
	idx := se.search(value)
	if idx < len(se.entries) {
		e := &se.entries[idx]
		if query.CompareValues(e.value, value) == 0 {
			// 值已存在：追加 docKey（去重）。
			for _, k := range e.docKeys {
				if k == docKey {
					return // 已存在，不重复添加
				}
			}
			e.docKeys = append(e.docKeys, docKey)
			return
		}
	}
	// 值不存在：在 idx 处插入新条目。
	se.entries = append(se.entries, sortedEntry{})
	copy(se.entries[idx+1:], se.entries[idx:])
	se.entries[idx] = sortedEntry{value: value, docKeys: []string{docKey}}
}

// remove 从排序列表中移除指定 (value, docKey)。若该值的 docKeys 为空则删除整条。
func (se *sortedEntries) remove(value any, docKey string) {
	idx := se.search(value)
	if idx >= len(se.entries) {
		return
	}
	e := &se.entries[idx]
	if query.CompareValues(e.value, value) != 0 {
		return // 值不存在
	}
	// 从 docKeys 中移除指定 key。
	for i, k := range e.docKeys {
		if k == docKey {
			e.docKeys = append(e.docKeys[:i], e.docKeys[i+1:]...)
			break
		}
	}
	if len(e.docKeys) == 0 {
		// 删除整条条目。
		se.entries = append(se.entries[:idx], se.entries[idx+1:]...)
	}
}

// search 使用二分查找定位 value 在 entries 中的插入位置（或已存在时的索引）。
// 使用 query.CompareValues 进行 BSON 排序比较。
func (se *sortedEntries) search(value any) int {
	return sort.Search(len(se.entries), func(i int) bool {
		return query.CompareValues(se.entries[i].value, value) >= 0
	})
}

// rangeScan 范围扫描：返回所有在区间 [lo, hi] 内的条目（含边界）。
// lo/hi 为 nil 表示无边界。
// 返回的条目按索引顺序排列，可直接用于索引顺序输出。
func (se *sortedEntries) rangeScan(rb rangeBound) []sortedEntry {
	if len(se.entries) == 0 {
		return nil
	}

	// 定位下界。
	start := 0
	if rb.hasLo {
		start = sort.Search(len(se.entries), func(i int) bool {
			c := query.CompareValues(se.entries[i].value, rb.lo)
			return c > 0 || (c == 0 && rb.loInclusive)
		})
	}

	// 定位上界。
	end := len(se.entries)
	if rb.hasHi {
		end = sort.Search(len(se.entries), func(i int) bool {
			c := query.CompareValues(se.entries[i].value, rb.hi)
			return c > 0 || (c == 0 && !rb.hiInclusive)
		})
	}

	if start >= end {
		return nil
	}

	// 复制结果（避免外部修改影响内部结构）。
	out := make([]sortedEntry, end-start)
	copy(out, se.entries[start:end])
	return out
}

// iterateAll 返回所有条目（按索引顺序），用于 sort 免排序。
func (se *sortedEntries) iterateAll() []sortedEntry {
	if len(se.entries) == 0 {
		return nil
	}
	out := make([]sortedEntry, len(se.entries))
	copy(out, se.entries)
	return out
}
