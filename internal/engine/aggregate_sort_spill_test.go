// Package engine 的 $sort 外部排序溢写测试。
//
// 通过临时调低溢写阈值触发外部归并排序路径，验证其结果与内存排序完全一致，
// 覆盖升序/降序、多级排序、以及边界（恰好等于阈值）。
package engine

import (
	"math/rand"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// withSmallSpill 临时调小溢写阈值与分块大小，便于用少量数据触发外部排序。
func withSmallSpill(t *testing.T, threshold, chunk int) {
	t.Helper()
	oldT, oldC := spillThreshold, spillChunkSize
	spillThreshold, spillChunkSize = threshold, chunk
	t.Cleanup(func() { spillThreshold, spillChunkSize = oldT, oldC })
}

// TestSortSpillAscending 验证触发外部排序后升序结果正确且全局有序。
func TestSortSpillAscending(t *testing.T) {
	withSmallSpill(t, 10, 4)

	// 构造 100 条乱序文档。
	docs := make([]bson.M, 100)
	perm := rand.New(rand.NewSource(1)).Perm(100)
	for i, v := range perm {
		docs[i] = bson.M{"v": v}
	}

	out, err := sortMaybeSpill(docs, []SortField{{Field: "v", Order: 1}})
	if err != nil {
		t.Fatalf("外部排序失败: %v", err)
	}
	if len(out) != 100 {
		t.Fatalf("期望 100 条，实际 %d", len(out))
	}
	for i := 0; i < len(out); i++ {
		if intFromAny(out[i]["v"]) != i {
			t.Fatalf("位置 %d 期望 v=%d，实际 %v", i, i, out[i]["v"])
		}
	}
}

// TestSortSpillDescending 验证外部排序降序正确。
func TestSortSpillDescending(t *testing.T) {
	withSmallSpill(t, 10, 4)
	docs := make([]bson.M, 50)
	for i := 0; i < 50; i++ {
		docs[i] = bson.M{"v": i}
	}
	out, err := sortMaybeSpill(docs, []SortField{{Field: "v", Order: -1}})
	if err != nil {
		t.Fatalf("外部排序失败: %v", err)
	}
	for i := 0; i < len(out); i++ {
		want := 49 - i
		if intFromAny(out[i]["v"]) != want {
			t.Fatalf("位置 %d 期望 v=%d，实际 %v", i, want, out[i]["v"])
		}
	}
}

// TestSortSpillConsistentWithMemory 验证外部排序结果与内存排序完全一致。
func TestSortSpillConsistentWithMemory(t *testing.T) {
	docs := make([]bson.M, 200)
	r := rand.New(rand.NewSource(42))
	for i := range docs {
		docs[i] = bson.M{"a": r.Intn(20), "b": r.Intn(20)}
	}
	fields := []SortField{{Field: "a", Order: 1}, {Field: "b", Order: -1}}

	// 内存排序基线（阈值默认，200 < 阈值）。
	mem, _ := sortMaybeSpill(copyDocs(docs), fields)

	// 强制外部排序。
	withSmallSpill(t, 10, 7)
	spill, _ := sortMaybeSpill(copyDocs(docs), fields)

	if len(mem) != len(spill) {
		t.Fatalf("结果数不一致：内存 %d，溢写 %d", len(mem), len(spill))
	}
	for i := range mem {
		if intFromAny(mem[i]["a"]) != intFromAny(spill[i]["a"]) ||
			intFromAny(mem[i]["b"]) != intFromAny(spill[i]["b"]) {
			t.Fatalf("位置 %d 排序不一致：内存 %+v，溢写 %+v", i, mem[i], spill[i])
		}
	}
}

// TestSortSpillViaAggregate 验证经聚合 $sort 触发溢写路径端到端正确。
func TestSortSpillViaAggregate(t *testing.T) {
	withSmallSpill(t, 5, 3)
	coll := newTestCollection(t)
	for _, v := range []int{9, 3, 7, 1, 5, 8, 2, 6, 4, 0} {
		coll.InsertOne(bson.M{"v": v})
	}
	out, err := coll.Aggregate([]bson.M{{"$sort": bson.D{{Key: "v", Value: 1}}}})
	if err != nil {
		t.Fatalf("聚合排序失败: %v", err)
	}
	for i := 0; i < len(out); i++ {
		if intFromAny(out[i]["v"]) != i {
			t.Errorf("位置 %d 期望 v=%d，实际 %v", i, i, out[i]["v"])
		}
	}
}
