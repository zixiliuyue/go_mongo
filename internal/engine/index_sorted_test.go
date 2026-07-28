// Package engine 的有序索引结构单元测试。
//
// 覆盖 sortedEntries 的插入/删除/二分查找/范围扫描/顺序迭代等核心行为，
// 以及跨数据类型的排序正确性。
package engine

import (
	"testing"
)

// collectDocKeys 将范围扫描结果展开为 docKey 列表，便于断言。
func collectDocKeys(entries []sortedEntry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.docKeys...)
	}
	return out
}

// TestSortedEntriesInsertOrder 验证插入后条目按值升序排列。
func TestSortedEntriesInsertOrder(t *testing.T) {
	se := newSortedEntries("age")
	// 乱序插入。
	se.insert(30, "k30")
	se.insert(10, "k10")
	se.insert(20, "k20")

	if se.len() != 3 {
		t.Fatalf("期望 3 个条目，实际 %d", se.len())
	}
	want := []any{10, 20, 30}
	for i, e := range se.entries {
		if e.value != want[i] {
			t.Errorf("位置 %d 期望 %v，实际 %v", i, want[i], e.value)
		}
	}
}

// TestSortedEntriesDuplicateValue 验证相同值追加到同一条目的 docKeys。
func TestSortedEntriesDuplicateValue(t *testing.T) {
	se := newSortedEntries("age")
	se.insert(10, "a")
	se.insert(10, "b")
	se.insert(10, "a") // 重复 docKey 应去重

	if se.len() != 1 {
		t.Fatalf("相同值应合并为 1 个条目，实际 %d", se.len())
	}
	if len(se.entries[0].docKeys) != 2 {
		t.Errorf("期望 2 个 docKey（去重后），实际 %d", len(se.entries[0].docKeys))
	}
}

// TestSortedEntriesRemove 验证删除 docKey 及空条目清理。
func TestSortedEntriesRemove(t *testing.T) {
	se := newSortedEntries("age")
	se.insert(10, "a")
	se.insert(10, "b")
	se.insert(20, "c")

	se.remove(10, "a")
	if len(se.entries[0].docKeys) != 1 || se.entries[0].docKeys[0] != "b" {
		t.Errorf("删除后应仅剩 b，实际 %+v", se.entries[0].docKeys)
	}
	// 删除 value=10 的最后一个 docKey，整条应被移除。
	se.remove(10, "b")
	if se.len() != 1 || se.entries[0].value != 20 {
		t.Errorf("空条目应被清理，仅剩 value=20，实际 %+v", se.entries)
	}
}

// TestSortedEntriesRangeScan 验证范围扫描的开闭边界。
func TestSortedEntriesRangeScan(t *testing.T) {
	se := newSortedEntries("age")
	for _, v := range []int{10, 20, 30, 40, 50} {
		se.insert(v, "k")
	}

	cases := []struct {
		name  string
		rb    rangeBound
		count int // 期望命中的条目数
	}{
		{"gte30", rangeBound{hasLo: true, lo: 30, loInclusive: true}, 3},                                            // 30,40,50
		{"gt30", rangeBound{hasLo: true, lo: 30, loInclusive: false}, 2},                                            // 40,50
		{"lte20", rangeBound{hasHi: true, hi: 20, hiInclusive: true}, 2},                                            // 10,20
		{"lt20", rangeBound{hasHi: true, hi: 20, hiInclusive: false}, 1},                                            // 10
		{"between", rangeBound{hasLo: true, lo: 20, loInclusive: false, hasHi: true, hi: 40, hiInclusive: true}, 2}, // 30,40
	}
	for _, c := range cases {
		got := se.rangeScan(c.rb)
		if len(got) != c.count {
			t.Errorf("%s: 期望 %d 个条目，实际 %d", c.name, c.count, len(got))
		}
	}
}

// TestSortedEntriesIterateAll 验证顺序迭代返回全部条目。
func TestSortedEntriesIterateAll(t *testing.T) {
	se := newSortedEntries("age")
	se.insert(2, "b")
	se.insert(1, "a")
	all := se.iterateAll()
	keys := collectDocKeys(all)
	if len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Errorf("顺序迭代应返回 [a, b]，实际 %v", keys)
	}
}

// TestSortedEntriesEmpty 验证空列表的范围扫描/迭代不 panic 且返回空。
func TestSortedEntriesEmpty(t *testing.T) {
	se := newSortedEntries("age")
	if got := se.rangeScan(rangeBound{hasLo: true, lo: 1, loInclusive: true}); got != nil {
		t.Errorf("空列表范围扫描应返回 nil，实际 %v", got)
	}
	if got := se.iterateAll(); got != nil {
		t.Errorf("空列表迭代应返回 nil，实际 %v", got)
	}
}
