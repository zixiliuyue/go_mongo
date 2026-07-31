// Package wire 的模糊测试：验证协议解析器对任意/畸形字节输入的健壮性。
//
// 数据库直接解析来自网络的不可信输入，解析器必须“永不 panic、永不越界”，
// 对畸形输入应返回错误而非崩溃。FuzzParseMessage 用随机字节喂给 ReadMessage
// 与 DecodeOpMsg，确保它们在任何输入下都安全返回。
package wire

import (
	"bytes"
	"testing"
)

// FuzzParseMessage 对线路协议解析器做模糊测试。
//
// 运行：go test -run=^$ -fuzz=FuzzParseMessage ./internal/wire/
func FuzzParseMessage(f *testing.F) {
	// 种子语料：合法与边界输入，帮助 fuzz 引擎从有意义的样本出发。
	f.Add([]byte{})                                   // 空输入
	f.Add([]byte{0x10, 0x00, 0x00, 0x00})             // 仅长度前缀
	f.Add(bytes.Repeat([]byte{0x00}, 16))             // 全零头部
	f.Add([]byte{0xff, 0xff, 0xff, 0x7f, 0, 0, 0, 0}) // 超大声明长度

	f.Fuzz(func(t *testing.T, data []byte) {
		// ReadMessage 不得 panic：畸形输入应返回 error。
		if msg, err := ReadMessage(bytes.NewReader(data)); err == nil && msg != nil {
			// 若成功解析出消息，进一步尝试解码 OP_MSG body，同样不得 panic。
			_, _ = DecodeOpMsg(msg.Body)
		}
		// 直接对原始字节尝试 OP_MSG 解码，覆盖 body 解析路径。
		_, _ = DecodeOpMsg(data)
	})
}
