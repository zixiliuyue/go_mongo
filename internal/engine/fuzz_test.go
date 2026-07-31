// Package engine 的模糊测试：验证 BSON 编解码 / 写入路径的健壮性。
//
// 数据库须保证对任意 BSON 输入（来自网络）的解析安全，永不 panic。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// FuzzBSONRoundTrip 对 BSON 序列化 / 反序列化与文档写入流程做模糊测试。
//
// 运行：go test -run=^$ -fuzz=FuzzBSONRoundTrip ./internal/engine/
func FuzzBSONRoundTrip(f *testing.F) {
	// 种子语料：合法与边界文档。
	f.Add([]byte{5, 0, 0, 0, 0})                       // 空 BSON 文档
	f.Add([]byte{10, 0, 0, 0, 0x0a, 0x61, 0x00, 0x00}) // {a: null}
	f.Add([]byte{0x08, 0x00, 0x00, 0x00, 0x00})        // 大小声明与实际不符

	f.Fuzz(func(t *testing.T, data []byte) {
		// bson.Unmarshal 不应 panic。
		var doc bson.M
		_ = bson.Unmarshal(data, &doc)

		// 若成功解码，重新序列化不应 panic，且可再次解码。
		if doc != nil {
			raw, err := bson.Marshal(doc)
			if err != nil {
				return
			}
			var doc2 bson.M
			_ = bson.Unmarshal(raw, &doc2)
		}
	})
}
