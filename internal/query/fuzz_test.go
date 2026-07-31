// Package query 的模糊测试：验证 Compile 对任意畸形过滤条件的健壮性。
//
// 查询条件解析器必须在“生产环境接受来自网络的不可信文档”的前提下保持安全，
// 对任意结构的 filter 永不 panic、只返回可处理的错误。
//
// 说明：Go 的原生 fuzz 只支持基础类型作为语料，因此这里以 BSON 字节为输入，
// 先反序列化为 map 再喂给 Compile，从而覆盖“任意过滤文档结构”的解析路径。
package query

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// seedFilter 是构造种子语料的辅助：把过滤 map 序列化为 BSON 字节。
func seedFilter(filter bson.M) []byte {
	raw, _ := bson.Marshal(filter)
	return raw
}

// FuzzCompileFilter 对查询编译 / 匹配流程做模糊测试。
//
// 运行：go test -run=^$ -fuzz=FuzzCompileFilter ./internal/query/
func FuzzCompileFilter(f *testing.F) {
	// 种子语料：合法与边界条件（序列化为 BSON 字节）。
	f.Add(seedFilter(bson.M{"a": 1}))
	f.Add(seedFilter(bson.M{"a": bson.M{"$gte": 5}}))
	f.Add(seedFilter(bson.M{"a": bson.M{"$in": bson.A{1, 2, 3}}}))
	f.Add(seedFilter(bson.M{"a": bson.M{"$elemMatch": bson.M{"b": 1}}}))
	f.Add(seedFilter(bson.M{"a.b.c": bson.M{"$exists": true}}))
	f.Add(seedFilter(bson.M{"$and": bson.A{bson.M{"a": 1}, bson.M{"b": 2}}}))
	f.Add(seedFilter(bson.M{"$or": bson.A{bson.M{"a": 1}, bson.M{"b": 2}}}))
	f.Add(seedFilter(bson.M{"a": bson.M{"$regex": ".*"}}))
	f.Add(seedFilter(bson.M{"a": bson.M{"$size": 0}}))
	// 非法操作符（边界）。
	f.Add(seedFilter(bson.M{"a": bson.M{"$unknown": 1}}))
	f.Add(seedFilter(bson.M{"a": bson.M{"$in": 123}}))

	f.Fuzz(func(t *testing.T, raw []byte) {
		// 先把字节反序列化为过滤 map；非法 BSON 直接跳过（非本测试目标）。
		var filter bson.M
		if err := bson.Unmarshal(raw, &filter); err != nil {
			return
		}
		// Compile 不得 panic：畸形/非法 filter 应返回 error，不能崩溃。
		m, err := Compile(map[string]any(filter))
		if err != nil {
			return // 合法错误，不是崩溃
		}
		// 若编译成功，Match 任意文档也不得 panic。
		_ = m.Match(map[string]any{
			"a": 1, "b": "hello", "c": []any{1, 2, 3},
			"d": map[string]any{"e": 42},
		})
		_ = m.Match(map[string]any{})
	})
}
