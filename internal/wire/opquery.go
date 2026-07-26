// Package wire 的 OP_QUERY 解析与 OP_REPLY 编码。
//
// 部分驱动在建立连接时会以 OP_QUERY 发送握手命令（如 isMaster/hello，
// 集合名为 "<db>.$cmd"）。服务器需以 OP_REPLY 回应。此处实现这一兼容路径。
//
// OP_QUERY 负载布局：
//
//	| flags(4) | fullCollectionName(cstring) | numberToSkip(4) |
//	| numberToReturn(4) | query(BSON) | [returnFieldsSelector(BSON)] |
package wire

import (
	"encoding/binary"
	"fmt"

	"go.mongodb.org/mongo-driver/bson"
)

// OpQueryRequest 表示解析后的 OP_QUERY 请求。
type OpQueryRequest struct {
	FullCollectionName string // 形如 "admin.$cmd"
	Query              bson.D // 查询/命令文档
}

// DecodeOpQuery 解析 OP_QUERY 负载。
func DecodeOpQuery(body []byte) (*OpQueryRequest, error) {
	if len(body) < 4 {
		return nil, fmt.Errorf("OP_QUERY 负载过短")
	}
	offset := 4 // 跳过 flags

	name, n := readCString(body[offset:])
	offset += n

	// 跳过 numberToSkip(4) 与 numberToReturn(4)。
	if offset+8 > len(body) {
		return nil, fmt.Errorf("OP_QUERY 负载不完整")
	}
	offset += 8

	query, _, err := readBSONDoc(body[offset:])
	if err != nil {
		return nil, err
	}
	return &OpQueryRequest{FullCollectionName: name, Query: query}, nil
}

// EncodeOpReply 将单个文档编码为 OP_REPLY 消息（含头部），用于响应 OP_QUERY。
//
// OP_REPLY 负载布局：
//
//	| responseFlags(4) | cursorID(8) | startingFrom(4) | numberReturned(4) | documents... |
func EncodeOpReply(responseTo int32, doc bson.D) ([]byte, error) {
	raw, err := bson.Marshal(doc)
	if err != nil {
		return nil, err
	}
	bodyLen := 4 + 8 + 4 + 4 + len(raw)
	total := headerSize + bodyLen
	buf := make([]byte, total)

	writeHeader(buf, Header{
		MessageLength: int32(total),
		RequestID:     0,
		ResponseTo:    responseTo,
		OpCode:        OpReply,
	})
	off := headerSize
	binary.LittleEndian.PutUint32(buf[off:], 0)    // responseFlags
	binary.LittleEndian.PutUint64(buf[off+4:], 0)  // cursorID
	binary.LittleEndian.PutUint32(buf[off+12:], 0) // startingFrom
	binary.LittleEndian.PutUint32(buf[off+16:], 1) // numberReturned = 1
	copy(buf[off+20:], raw)
	return buf, nil
}
