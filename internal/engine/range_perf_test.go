// Package engine 的范围索引性能基准与性能验收测试。
//
// 验收标准“范围查询性能提升≥10 倍（对比全表扫描）”在单测中以“检查的文档数
// （docsExamined）下降倍数”作为确定性代理指标验证——它直接反映索引避免了多少
// 无谓的文档读取，比易受机器负载影响的墙钟时间更稳定可复现。
// BenchmarkRange* 则提供真实墙钟时间对比，供人工性能评估参考。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// TestRangeIndexPerfReduction 验证范围查询命中索引后 docsExamined 相对全表下降 ≥10 倍。
func TestRangeIndexPerfReduction(t *testing.T) {
	const n = 10000
	// 无索引集合：全表扫描基线。
	plain := newTestCollection(t)
	indexed := newTestCollection(t)
	for i := 0; i < n; i++ {
		doc := bson.M{"_id": i, "age": i}
		if _, err := plain.InsertOne(doc); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
		if _, err := indexed.InsertOne(bson.M{"_id": i, "age": i}); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}
	if err := indexed.CreateIndex("age_1", []IndexKey{{Field: "age", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}

	// 查询 age >= 9900：命中约 100 条（占全表 1%）。
	filter := bson.M{"age": bson.M{"$gte": 9900}}
	planPlain, _ := plain.Explain(filter)
	planIdx, _ := indexed.Explain(filter)

	if planPlain.Stage != StageCollScan {
		t.Fatalf("无索引集合应为 COLLSCAN，实际 %s", planPlain.Stage)
	}
	if planIdx.Stage != StageIXScan {
		t.Fatalf("有索引集合应为 IXSCAN，实际 %s", planIdx.Stage)
	}
	// 结果条数应一致（正确性）。
	if planPlain.NReturned != planIdx.NReturned {
		t.Fatalf("有/无索引返回条数不一致：%d vs %d", planPlain.NReturned, planIdx.NReturned)
	}
	// docsExamined 下降倍数 ≥10。
	if planIdx.DocsExamined == 0 {
		t.Fatal("索引扫描 docsExamined 不应为 0")
	}
	reduction := float64(planPlain.DocsExamined) / float64(planIdx.DocsExamined)
	if reduction < 10 {
		t.Errorf("期望 docsExamined 下降 ≥10 倍，实际 %.1f 倍（全表 %d / 索引 %d）",
			reduction, planPlain.DocsExamined, planIdx.DocsExamined)
	}
	t.Logf("范围查询 docsExamined：全表 %d，索引 %d，下降 %.1f 倍",
		planPlain.DocsExamined, planIdx.DocsExamined, reduction)
}

// benchRangeCollection 构建含 n 条 age 文档的集合，withIndex 决定是否建索引。
func benchRangeCollection(b *testing.B, n int, withIndex bool) *Collection {
	b.Helper()
	store, err := storage.Open(storage.Options{Dir: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	coll := New(store, nil).Collection("bench.range")
	for i := 0; i < n; i++ {
		coll.InsertOne(bson.M{"_id": i, "age": i})
	}
	if withIndex {
		coll.CreateIndex("age_1", []IndexKey{{Field: "age", Order: 1}})
	}
	return coll
}

// BenchmarkRangeScanNoIndex 测量无索引时范围查询（全表扫描）性能。
func BenchmarkRangeScanNoIndex(b *testing.B) {
	coll := benchRangeCollection(b, 10000, false)
	filter := bson.M{"age": bson.M{"$gte": 9900}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := coll.Find(filter, 0); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRangeScanWithIndex 测量命中范围索引时的查询性能。
func BenchmarkRangeScanWithIndex(b *testing.B) {
	coll := benchRangeCollection(b, 10000, true)
	filter := bson.M{"age": bson.M{"$gte": 9900}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := coll.Find(filter, 0); err != nil {
			b.Fatal(err)
		}
	}
}
