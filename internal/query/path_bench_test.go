// Package query 的路径解析优化基准测试。
//
// 隔离测量“编译期预切分路径 + 每文档复用”相较“每次 strings.Split”的收益。
// 该基准直接在匹配层度量，排除存储/BSON 解码等外部开销，能清晰反映路径预切分本身
// 对高频嵌套字段匹配的加速。
package query

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// benchDoc 是含多层嵌套的测试文档。
var benchDoc = bson.M{
	"user": bson.M{"profile": bson.M{"contact": bson.M{"age": 42}}},
}

// BenchmarkResolveFieldSplitEachTime 模拟“每次匹配都 strings.Split”的旧行为。
func BenchmarkResolveFieldSplitEachTime(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		// resolveField 内部每次 splitPath，等价于优化前每文档切分。
		if _, ok := resolveField(benchDoc, "user.profile.contact.age"); !ok {
			b.Fatal("应解析到值")
		}
	}
}

// BenchmarkResolveFieldPrecut 模拟“编译期预切分一次、每文档复用”的新行为。
func BenchmarkResolveFieldPrecut(b *testing.B) {
	parts := splitPath("user.profile.contact.age") // 编译期一次
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := resolveFieldParts(benchDoc, parts); !ok {
			b.Fatal("应解析到值")
		}
	}
}

// BenchmarkCompiledMatcherNested 度量编译后的匹配器对嵌套路径的整体匹配吞吐
// （路径已在编译期切分，Match 时零额外 split）。
func BenchmarkCompiledMatcherNested(b *testing.B) {
	m, _ := Compile(map[string]any{"user.profile.contact.age": map[string]any{"$gte": 10}})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !m.Match(benchDoc) {
			b.Fatal("应匹配")
		}
	}
}
