// Package engine 的文档解码缓存基准：对比启用/禁用缓存时重复 Count 的耗时与分配。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// BenchmarkCountFilteredWithDocCache 测量启用文档解码缓存时的重复过滤计数。
// 与 BenchmarkCountFiltered（未启用缓存）对比，反映消除重复 bson.Unmarshal 的收益。
func BenchmarkCountFilteredWithDocCache(b *testing.B) {
	e := benchEngine(b)
	e.EnableDocCache(benchN + 100) // 容量足以缓存整表
	c := e.Collection("bench.countdc")
	seedNestedDocs(b, c, benchN)
	filter := bson.M{"tag": bson.M{"$lt": 3}}
	// 预热：首轮填充缓存。
	if _, err := c.Count(filter); err != nil {
		b.Fatalf("预热失败: %v", err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := c.Count(filter); err != nil {
			b.Fatalf("计数失败: %v", err)
		}
	}
}

// BenchmarkCountAllWithDocCache 测量启用缓存时的全量计数。
func BenchmarkCountAllWithDocCache(b *testing.B) {
	e := benchEngine(b)
	e.EnableDocCache(benchN + 100)
	c := e.Collection("bench.countadc")
	seedNestedDocs(b, c, benchN)
	if _, err := c.Count(bson.M{"tag": bson.M{"$gte": 0}}); err != nil {
		b.Fatalf("预热失败: %v", err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := c.Count(bson.M{"tag": bson.M{"$gte": 0}}); err != nil {
			b.Fatalf("计数失败: %v", err)
		}
	}
}
