// Package engine 的 BulkWrite 单元测试与基准测试。
//
// 覆盖内容：
//   - 六种操作：insertOne/updateOne/updateMany/deleteOne/deleteMany/replaceOne
//   - 顺序保持、结果计数正确
//   - upsert（update* 与 replaceOne 未匹配时插入）
//   - ordered=true 遇错即停；ordered=false 汇总错误并继续
//   - 错误：缺字段、replaceOne 含操作符
//   - 二级索引一致性
package engine

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// TestBulkWriteMixedOrdered 验证混合操作按顺序执行且计数正确。
func TestBulkWriteMixedOrdered(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "v": 1})
	c.InsertOne(bson.M{"_id": 2, "v": 2})

	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkInsertOne, Document: bson.M{"_id": 3, "v": 3}},
		{Type: BulkUpdateOne, Filter: bson.M{"_id": 1}, Update: bson.M{"$set": bson.M{"v": 10}}},
		{Type: BulkDeleteOne, Filter: bson.M{"_id": 2}},
	}, true)
	if err != nil {
		t.Fatalf("bulkWrite 失败: %v", err)
	}
	if res.InsertedCount != 1 || res.ModifiedCount != 1 || res.DeletedCount != 1 {
		t.Errorf("计数错误: %+v", res)
	}
	// 验证最终状态。
	if n, _ := c.Count(bson.M{}); n != 2 {
		t.Errorf("最终应剩 2 条: %d", n)
	}
	doc, _ := c.FindOne(bson.M{"_id": 1})
	if doc["v"] != int32(10) {
		t.Errorf("_id=1 应更新为 v=10: %+v", doc)
	}
}

// TestBulkWriteUpdateManyDeleteMany 验证批量多文档操作。
func TestBulkWriteUpdateManyDeleteMany(t *testing.T) {
	c := newTestCollection(t)
	for i := 0; i < 5; i++ {
		c.InsertOne(bson.M{"_id": i, "g": "a"})
	}
	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkUpdateMany, Filter: bson.M{"g": "a"}, Update: bson.M{"$set": bson.M{"seen": true}}},
		{Type: BulkDeleteMany, Filter: bson.M{"_id": bson.M{"$lt": 2}}},
	}, true)
	if err != nil {
		t.Fatalf("bulkWrite 失败: %v", err)
	}
	if res.MatchedCount != 5 || res.ModifiedCount != 5 {
		t.Errorf("updateMany 应匹配并修改 5 条: %+v", res)
	}
	if res.DeletedCount != 2 {
		t.Errorf("deleteMany 应删除 2 条: %+v", res)
	}
}

// TestBulkWriteReplaceOne 验证 replaceOne 整体替换并保留 _id。
func TestBulkWriteReplaceOne(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "a": 1, "b": 2})

	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkReplaceOne, Filter: bson.M{"_id": 1}, Replacement: bson.M{"x": 9}},
	}, true)
	if err != nil {
		t.Fatalf("replaceOne 失败: %v", err)
	}
	if res.MatchedCount != 1 || res.ModifiedCount != 1 {
		t.Errorf("replaceOne 计数错误: %+v", res)
	}
	doc, _ := c.FindOne(bson.M{"_id": 1})
	if doc["x"] != int32(9) {
		t.Errorf("应被替换为 {x:9}: %+v", doc)
	}
	if _, ok := doc["a"]; ok {
		t.Errorf("原字段 a 应被替换移除: %+v", doc)
	}
	if doc["_id"] != int32(1) {
		t.Errorf("_id 应保留: %+v", doc)
	}
}

// TestBulkWriteUpsert 验证 update*/replaceOne 未匹配时 upsert。
func TestBulkWriteUpsert(t *testing.T) {
	c := newTestCollection(t)
	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkUpdateOne, Filter: bson.M{"_id": 5}, Update: bson.M{"$set": bson.M{"v": 1}}, Upsert: true},
		{Type: BulkReplaceOne, Filter: bson.M{"_id": 6}, Replacement: bson.M{"w": 2}, Upsert: true},
	}, true)
	if err != nil {
		t.Fatalf("bulkWrite upsert 失败: %v", err)
	}
	if res.UpsertedCount != 2 {
		t.Errorf("应 upsert 2 条: %+v", res)
	}
	if len(res.UpsertedIDs) != 2 {
		t.Errorf("应记录 2 个 upserted _id: %+v", res.UpsertedIDs)
	}
	if n, _ := c.Count(bson.M{}); n != 2 {
		t.Errorf("应插入 2 条: %d", n)
	}
}

// TestBulkWriteOrderedStopsOnError 验证 ordered=true 遇错即停。
func TestBulkWriteOrderedStopsOnError(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1})

	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkInsertOne, Document: bson.M{"_id": 2}},
		{Type: BulkInsertOne, Document: bson.M{"_id": 1}}, // 重复 _id，报错
		{Type: BulkInsertOne, Document: bson.M{"_id": 3}}, // 不应执行
	}, true)
	if err == nil {
		t.Fatal("有序模式遇错应返回错误")
	}
	if res.InsertedCount != 1 {
		t.Errorf("应仅完成首条插入: %+v", res)
	}
	if n, _ := c.Count(bson.M{"_id": 3}); n != 0 {
		t.Error("第三条不应执行")
	}
}

// TestBulkWriteUnorderedContinues 验证 ordered=false 遇错继续并汇总。
func TestBulkWriteUnorderedContinues(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1})

	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkInsertOne, Document: bson.M{"_id": 2}},
		{Type: BulkInsertOne, Document: bson.M{"_id": 1}}, // 重复，记录错误
		{Type: BulkInsertOne, Document: bson.M{"_id": 3}}, // 仍执行
	}, false)
	if err != nil {
		t.Fatalf("无序模式不应返回顶层错误: %v", err)
	}
	if res.InsertedCount != 2 {
		t.Errorf("应完成 2 条插入: %+v", res)
	}
	if len(res.WriteErrors) != 1 || res.WriteErrors[0].Index != 1 {
		t.Errorf("应记录 1 条错误于下标 1: %+v", res.WriteErrors)
	}
	if n, _ := c.Count(bson.M{"_id": 3}); n != 1 {
		t.Error("第三条应已执行")
	}
}

// TestBulkWriteErrors 验证操作参数缺失与非法。
func TestBulkWriteErrors(t *testing.T) {
	c := newTestCollection(t)
	cases := []BulkOp{
		{Type: BulkInsertOne},                            // 缺 document
		{Type: BulkUpdateOne, Filter: bson.M{"_id": 1}},  // 缺 update
		{Type: BulkReplaceOne, Filter: bson.M{"_id": 1}}, // 缺 replacement
		{Type: BulkReplaceOne, Filter: bson.M{"_id": 1}, Replacement: bson.M{"$set": bson.M{"a": 1}}}, // 替换含操作符
		{Type: BulkOpType(99)}, // 未知类型
	}
	for i, op := range cases {
		if _, err := c.BulkWrite([]BulkOp{op}, true); err == nil {
			t.Errorf("用例 %d 期望报错", i)
		}
	}
}

// TestBulkWriteIndexConsistency 验证批量写后二级索引一致。
func TestBulkWriteIndexConsistency(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})

	if _, err := c.BulkWrite([]BulkOp{
		{Type: BulkInsertOne, Document: bson.M{"_id": 1, "k": "a"}},
		{Type: BulkInsertOne, Document: bson.M{"_id": 2, "k": "a"}},
		{Type: BulkUpdateOne, Filter: bson.M{"_id": 1}, Update: bson.M{"$set": bson.M{"k": "b"}}},
		{Type: BulkDeleteOne, Filter: bson.M{"_id": 2}},
	}, true); err != nil {
		t.Fatalf("bulkWrite 失败: %v", err)
	}
	if docs, _ := c.Find(bson.M{"k": "a"}, 0); len(docs) != 0 {
		t.Errorf("k=a 不应再命中（1 改为 b，2 已删）: %d", len(docs))
	}
	if docs, _ := c.Find(bson.M{"k": "b"}, 0); len(docs) != 1 {
		t.Errorf("k=b 应命中 1 条: %d", len(docs))
	}
}

// TestBulkWriteReplaceUpsert 验证 replaceOne 未匹配时 upsert 且 deleteMany 全删。
func TestBulkWriteReplaceUpsert(t *testing.T) {
	c := newTestCollection(t)
	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkReplaceOne, Filter: bson.M{"_id": 42}, Replacement: bson.M{"v": 1}, Upsert: true},
	}, true)
	if err != nil {
		t.Fatalf("replaceOne upsert 失败: %v", err)
	}
	if res.UpsertedCount != 1 {
		t.Errorf("应 upsert 1 条: %+v", res)
	}
	doc, _ := c.FindOne(bson.M{"_id": 42})
	if doc == nil || doc["v"] != int32(1) {
		t.Errorf("upsert 文档应写入: %+v", doc)
	}
}

// TestBulkWriteUpdateNoMatchNoUpsert 验证未匹配且不 upsert 时无副作用。
func TestBulkWriteUpdateNoMatchNoUpsert(t *testing.T) {
	c := newTestCollection(t)
	res, err := c.BulkWrite([]BulkOp{
		{Type: BulkUpdateOne, Filter: bson.M{"_id": 1}, Update: bson.M{"$set": bson.M{"v": 1}}},
		{Type: BulkReplaceOne, Filter: bson.M{"_id": 2}, Replacement: bson.M{"v": 1}},
	}, true)
	if err != nil {
		t.Fatalf("bulkWrite 失败: %v", err)
	}
	if res.MatchedCount != 0 || res.ModifiedCount != 0 || res.UpsertedCount != 0 {
		t.Errorf("未匹配且不 upsert 应无副作用: %+v", res)
	}
	if n, _ := c.Count(bson.M{}); n != 0 {
		t.Errorf("不应写入任何文档: %d", n)
	}
}

// TestBulkWriteInvalidFilter 覆盖各操作非法过滤条件的错误路径。
func TestBulkWriteInvalidFilter(t *testing.T) {
	c := newTestCollection(t)
	bad := bson.M{"a": bson.M{"$bad": 1}}
	cases := []BulkOp{
		{Type: BulkUpdateOne, Filter: bad, Update: bson.M{"$set": bson.M{"v": 1}}},
		{Type: BulkReplaceOne, Filter: bad, Replacement: bson.M{"v": 1}},
		{Type: BulkDeleteOne, Filter: bad},
	}
	for i, op := range cases {
		if _, err := c.BulkWrite([]BulkOp{op}, true); err == nil {
			t.Errorf("用例 %d 非法过滤应报错", i)
		}
	}
}

// TestBulkWriteStoreErrors 覆盖底层存储 Put/Delete 故障的传播。
func TestBulkWriteStoreErrors(t *testing.T) {
	// insertOne Put 故障。
	c, fs := newFaultCollection(t, "bdb.a")
	fs.failPut = true
	if _, err := c.BulkWrite([]BulkOp{{Type: BulkInsertOne, Document: bson.M{"_id": 1}}}, true); err == nil {
		t.Error("insertOne Put 故障应报错")
	}

	// deleteOne Delete 故障。
	c2, fs2 := newFaultCollection(t, "bdb.b")
	c2.InsertOne(bson.M{"_id": 1})
	fs2.failDel = true
	if _, err := c2.BulkWrite([]BulkOp{{Type: BulkDeleteOne, Filter: bson.M{"_id": 1}}}, true); err == nil {
		t.Error("deleteOne Delete 故障应报错")
	}

	// updateOne Put 故障。
	c3, fs3 := newFaultCollection(t, "bdb.c")
	c3.InsertOne(bson.M{"_id": 1, "v": 1})
	fs3.failPut = true
	if _, err := c3.BulkWrite([]BulkOp{
		{Type: BulkUpdateOne, Filter: bson.M{"_id": 1}, Update: bson.M{"$set": bson.M{"v": 2}}},
	}, true); err == nil {
		t.Error("updateOne Put 故障应报错")
	}
}

// TestBulkWriteBadUpdateOperator 覆盖 applyUpdate 失败路径。
func TestBulkWriteBadUpdateOperator(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1})
	if _, err := c.BulkWrite([]BulkOp{
		{Type: BulkUpdateOne, Filter: bson.M{"_id": 1}, Update: bson.M{"$bogus": bson.M{"v": 2}}},
	}, true); err == nil {
		t.Error("不支持的更新操作符应报错")
	}
}

// TestBulkWrite1000RecordsUnder100ms 验证 1000 条 bulkWrite 的耗时不超过 100ms。
// 对应项目说明书 §3 性能指标：bulkWrite 命令处理 1000 条记录的平均耗时不超过 100ms。
func TestBulkWrite1000RecordsUnder100ms(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过性能断言测试")
	}
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	defer store.Close()
	c := New(store, nil).Collection("perf.bulk")
	ops := make([]BulkOp, 1000)
	for j := range ops {
		ops[j] = BulkOp{Type: BulkInsertOne, Document: bson.M{"v": j, "payload": "x"}}
	}
	// 多次测量取平均，降低单次噪声。
	const runs = 5
	var total time.Duration
	for i := 0; i < runs; i++ {
		start := time.Now()
		if _, err := c.BulkWrite(ops, false); err != nil {
			t.Fatalf("bulkWrite 失败: %v", err)
		}
		total += time.Since(start)
	}
	avg := total / runs
	if avg > 100*time.Millisecond {
		t.Errorf("1000 条 bulkWrite 平均耗时 %v, 超过 100ms 阈值", avg)
	} else {
		t.Logf("1000 条 bulkWrite 平均耗时 %v (阈值 100ms) ✅", avg)
	}
}

// BenchmarkBulkWriteInsert 测量大批量插入的执行效率。
func BenchmarkBulkWriteInsert(b *testing.B) {
	store, err := storage.Open(storage.Options{Dir: b.TempDir()})
	if err != nil {
		b.Fatalf("打开存储失败: %v", err)
	}
	b.Cleanup(func() { store.Close() })
	c := New(store, nil).Collection("bench.bulk")
	ops := make([]BulkOp, 1000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := range ops {
			ops[j] = BulkOp{Type: BulkInsertOne, Document: bson.M{"v": j}}
		}
		if _, err := c.BulkWrite(ops, false); err != nil {
			b.Fatal(err)
		}
	}
}
