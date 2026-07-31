// Package engine 的性能基准测试：针对本轮优化点建立可量化的前后对比基线。
//
// 覆盖三类热点场景：
//   - _id 等值查询/更新/删除：验证主键直取快路径相较全表扫描的提升；
//   - TTL 回收：验证线性回收相较 O(n²) 逐条删除的提升。
//
// 运行方式（示例）：
//
//	go test ./internal/engine/ -run '^$' -bench 'BenchmarkID|BenchmarkTTL' -benchmem
//
// 说明：这些基准以“集合中已有 N 条文档”为背景，测量单次按 _id 定位或一轮 TTL
// 回收的耗时与分配，能直接反映算法复杂度从 O(n)/O(n²) 降为 O(1)/O(n) 的收益。
package engine

import (
	"fmt"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// benchEngine 创建基于临时目录的引擎，供基准测试使用。
func benchEngine(b *testing.B) *Engine {
	b.Helper()
	store, err := storage.Open(storage.Options{Dir: b.TempDir()})
	if err != nil {
		b.Fatalf("打开存储失败: %v", err)
	}
	b.Cleanup(func() { store.Close() })
	return New(store, nil)
}

// seedDocs 向集合插入 n 条文档，_id 为 0..n-1，附带可用于 TTL 的时间字段。
func seedDocs(b *testing.B, c *Collection, n int) {
	b.Helper()
	for i := 0; i < n; i++ {
		if _, err := c.InsertOne(bson.M{"_id": i, "v": i, "createdAt": time.Now()}); err != nil {
			b.Fatalf("插入失败: %v", err)
		}
	}
}

// benchN 是基准使用的数据规模。
const benchN = 5000

// BenchmarkIDFindOne 测量按 _id 等值查询单条的耗时（背景 benchN 条文档）。
func BenchmarkIDFindOne(b *testing.B) {
	e := benchEngine(b)
	c := e.Collection("bench.find")
	seedDocs(b, c, benchN)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		id := i % benchN
		docs, err := c.Find(bson.M{"_id": id}, 0)
		if err != nil || len(docs) != 1 {
			b.Fatalf("查询异常: err=%v n=%d", err, len(docs))
		}
	}
}

// BenchmarkIDUpdateOne 测量按 _id 更新单条的耗时。
func BenchmarkIDUpdateOne(b *testing.B) {
	e := benchEngine(b)
	c := e.Collection("bench.update")
	seedDocs(b, c, benchN)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		id := i % benchN
		if _, err := c.UpdateOne(bson.M{"_id": id}, bson.M{"$set": bson.M{"v": i}}); err != nil {
			b.Fatalf("更新异常: %v", err)
		}
	}
}

// BenchmarkIDDeleteInsert 测量按 _id 删除单条的耗时（删后补插以维持规模稳定）。
func BenchmarkIDDeleteInsert(b *testing.B) {
	e := benchEngine(b)
	c := e.Collection("bench.delete")
	seedDocs(b, c, benchN)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		id := i % benchN
		if _, err := c.DeleteOne(bson.M{"_id": id}); err != nil {
			b.Fatalf("删除异常: %v", err)
		}
		// 补插回同一 _id，保持集合规模恒定，使各轮可比。
		if _, err := c.InsertOne(bson.M{"_id": id, "v": id, "createdAt": time.Now()}); err != nil {
			b.Fatalf("补插异常: %v", err)
		}
	}
}

// BenchmarkTTLReap 测量一轮 TTL 回收的耗时：集合中约半数文档已过期。
func BenchmarkTTLReap(b *testing.B) {
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		e := benchEngine(b)
		c := e.Collection(fmt.Sprintf("bench.ttl%d", i))
		// 建 TTL 索引：createdAt 过期 100 秒。
		if err := c.CreateTTLIndex("ttl_createdAt", IndexKey{Field: "createdAt", Order: 1}, 100); err != nil {
			b.Fatalf("建 TTL 索引失败: %v", err)
		}
		now := time.Now()
		// 一半过期（远早于 cutoff），一半新鲜。
		for j := 0; j < benchN; j++ {
			ts := now
			if j%2 == 0 {
				ts = now.Add(-1 * time.Hour) // 过期
			}
			c.InsertOne(bson.M{"_id": j, "createdAt": ts})
		}
		b.StartTimer()

		if _, err := e.ReapExpired(now); err != nil {
			b.Fatalf("TTL 回收失败: %v", err)
		}
	}
}
