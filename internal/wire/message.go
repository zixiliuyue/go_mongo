// Package wire 实现 MongoDB 线路协议（Wire Protocol）的报文编解码。
//
// 现代 MongoDB 客户端主要使用 OP_MSG（opcode 2013）承载命令，
// 本文件实现 OP_MSG 与旧版 OP_QUERY（用于 isMaster 握手）的读写。
//
// 报文通用头部（MsgHeader）布局，均为小端序 int32：
//
//	| messageLength(4) | requestID(4) | responseTo(4) | opCode(4) |
package wire

import (
	"encoding/binary"
	"fmt"
	"io"
)

// 常用 opcode 定义。
const (
	OpReply = 1    // OP_REPLY：旧版查询响应
	OpQuery = 2004 // OP_QUERY：旧版查询（握手阶段可能使用）
	OpMsg   = 2013 // OP_MSG：现代命令消息
)

// headerSize 是 MsgHeader 的固定长度。
const headerSize = 16

// maxMessageSize 限制单条消息大小，防止恶意超大报文耗尽内存（48MB）。
const maxMessageSize = 48 * 1024 * 1024

// Header 表示消息头部。
type Header struct {
	MessageLength int32 // 整条消息的字节数（含头部）
	RequestID     int32 // 请求发起方分配的 ID
	ResponseTo    int32 // 响应时填写对应请求的 RequestID
	OpCode        int32 // 操作码
}

// Message 表示一条已读取的完整消息：头部 + 原始负载（不含头部）。
type Message struct {
	Header Header
	Body   []byte // opcode 之后的负载字节
}

// ReadMessage 从 r 读取一条完整消息。返回的 Body 不包含 16 字节头部。
func ReadMessage(r io.Reader) (*Message, error) {
	head := make([]byte, headerSize)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}

	h := Header{
		MessageLength: int32(binary.LittleEndian.Uint32(head[0:])),
		RequestID:     int32(binary.LittleEndian.Uint32(head[4:])),
		ResponseTo:    int32(binary.LittleEndian.Uint32(head[8:])),
		OpCode:        int32(binary.LittleEndian.Uint32(head[12:])),
	}

	if h.MessageLength < headerSize || h.MessageLength > maxMessageSize {
		return nil, fmt.Errorf("非法的消息长度: %d", h.MessageLength)
	}

	body := make([]byte, h.MessageLength-headerSize)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return &Message{Header: h, Body: body}, nil
}

// writeHeader 将头部写入缓冲区起始位置。
func writeHeader(buf []byte, h Header) {
	binary.LittleEndian.PutUint32(buf[0:], uint32(h.MessageLength))
	binary.LittleEndian.PutUint32(buf[4:], uint32(h.RequestID))
	binary.LittleEndian.PutUint32(buf[8:], uint32(h.ResponseTo))
	binary.LittleEndian.PutUint32(buf[12:], uint32(h.OpCode))
}
