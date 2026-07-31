// Package engine 第二轮优化的性能基准：字段路径解析与 Count 计数。
//
// 覆盖：
//   - BenchmarkMatchNestedPath：多字段（含嵌套点号路径）过滤的全表匹配，
//     用于衡量“编译期预切分路径”相较“每文档 strings.Split”的收益；
//   - BenchmarkCountAll / BenchmarkCountFiltered：大集合计数，衡量
//     count-only 扫描相较“物化全部匹配文档再取 len”的内存与耗时收益。
package engine

import (
	"fmt"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// seedNestedDocs 插入 n 条含嵌套字段的文档，供路径解析基准使用。
func seedNestedDocs(b *testing.B, c *Collection, n int) {
	b.Helper()
	for i := 0; i < n; i++ {
		_, err := c.InsertOne(bson.M{
			"_id":  i,
			"user": bson.M{"profile": bson.M{"age": i % 100, "city": fmt.Sprintf("c%d", i%10)}},
			"tag":  i % 7,
		})
		if err != nil {
			b.Fatalf("插入失败: %v", err)
		}
	}
}

// BenchmarkMatchNestedPath 测量带嵌套路径过滤的全表匹配耗时。
// 过滤条件含嵌套点号路径与普通字段，走全表扫描 + 逐文档匹配。
func BenchmarkMatchNestedPath(b *testing.B) {
	e := benchEngine(b)
	c := e.Collection("bench.nested")
	seedNestedDocs(b, c, benchN)
	filter := bson.M{"user.profile.age": bson.M{"$gte": 50}, "tag": bson.M{"$lt": 5}}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := c.Find(filter, 0); err != nil {
			b.Fatalf("查询失败: %v", err)
		}
	}
}

// BenchmarkCountFiltered 测量带过滤条件的计数耗时（全表扫描 + 谓词）。
func BenchmarkCountFiltered(b *testing.B) {
	e := benchEngine(b)
	c := e.Collection("bench.countf")
	seedNestedDocs(b, c, benchN)
	filter := bson.M{"tag": bson.M{"$lt": 3}}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := c.Count(filter); err != nil {
			b.Fatalf("计数失败: %v", err)
		}
	}
}

// BenchmarkCountAll 测量无过滤条件的全量计数耗时。
func BenchmarkCountAll(b *testing.B) {
	e := benchEngine(b)
	c := e.Collection("bench.counta")
	seedNestedDocs(b, c, benchN)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := c.Count(bson.M{}); err != nil {
			b.Fatalf("计数失败: %v", err)
		}
	}
}
