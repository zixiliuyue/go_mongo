// Package wire 的 OP_MSG 与 OP_QUERY 负载编解码。
//
// OP_MSG 负载布局：
//
//	| flagBits(4) | sections... |
//
// section 分两类：
//   - kind 0（Body）：紧跟一个 BSON 文档，即命令本身；
//   - kind 1（Document Sequence）：| size(4) | identifier(cstring) | docs... |
//     用于批量携带同类文档（如 insert 的 documents 数组）。
//
// 本实现读取时将 kind 1 的文档合并进命令文档对应的数组字段，
// 从而上层只需处理一个完整的命令 BSON 文档。
package wire

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"go.mongodb.org/mongo-driver/bson"
)

// DecodeOpMsg 解析 OP_MSG 负载，返回合并后的命令文档。
func DecodeOpMsg(body []byte) (bson.D, error) {
	if len(body) < 4 {
		return nil, fmt.Errorf("OP_MSG 负载过短")
	}
	// 跳过 4 字节 flagBits。
	offset := 4

	var command bson.D
	// section 标识符 -> 文档序列，稍后合并进命令文档。
	sequences := make(map[string][]bson.D)

	for offset < len(body) {
		kind := body[offset]
		offset++

		switch kind {
		case 0: // Body section：单个 BSON 命令文档
			doc, n, err := readBSONDoc(body[offset:])
			if err != nil {
				return nil, err
			}
			command = doc
			offset += n
		case 1: // Document Sequence section
			if offset+4 > len(body) {
				return nil, fmt.Errorf("OP_MSG 文档序列长度非法")
			}
			secSize := int(binary.LittleEndian.Uint32(body[offset:]))
			secEnd := offset + secSize
			if secEnd > len(body) {
				return nil, fmt.Errorf("OP_MSG 文档序列越界")
			}
			// 读取 identifier（cstring），紧跟其后是若干文档。
			idStart := offset + 4
			identifier, idLen := readCString(body[idStart:])
			docStart := idStart + idLen

			var docs []bson.D
			p := docStart
			for p < secEnd {
				doc, n, err := readBSONDoc(body[p:])
				if err != nil {
					return nil, err
				}
				docs = append(docs, doc)
				p += n
			}
			sequences[identifier] = docs
			offset = secEnd
		default:
			return nil, fmt.Errorf("不支持的 OP_MSG section kind: %d", kind)
		}
	}

	// 将文档序列合并回命令文档对应字段（如 "documents"/"updates"/"deletes"）。
	for id, docs := range sequences {
		arr := make(bson.A, 0, len(docs))
		for _, d := range docs {
			arr = append(arr, d)
		}
		command = append(command, bson.E{Key: id, Value: arr})
	}
	return command, nil
}

// EncodeOpMsg 将响应文档编码为完整的 OP_MSG 消息字节（含头部）。
// responseTo 应填写对应请求的 RequestID。
func EncodeOpMsg(responseTo int32, doc bson.D) ([]byte, error) {
	raw, err := bson.Marshal(doc)
	if err != nil {
		return nil, err
	}
	// 负载 = flagBits(4) + kind(1) + bsonDoc
	bodyLen := 4 + 1 + len(raw)
	total := headerSize + bodyLen
	buf := make([]byte, total)

	writeHeader(buf, Header{
		MessageLength: int32(total),
		RequestID:     0,
		ResponseTo:    responseTo,
		OpCode:        OpMsg,
	})
	// flagBits 全 0，kind=0，随后是命令文档。
	buf[headerSize+4] = 0
	copy(buf[headerSize+5:], raw)
	return buf, nil
}

// readBSONDoc 从 data 起始读取一个 BSON 文档，返回文档、消耗字节数与错误。
// BSON 文档前 4 字节是其总长度（含这 4 字节）。
func readBSONDoc(data []byte) (bson.D, int, error) {
	if len(data) < 4 {
		return nil, 0, fmt.Errorf("BSON 文档过短")
	}
	docLen := int(binary.LittleEndian.Uint32(data))
	if docLen < 5 || docLen > len(data) {
		return nil, 0, fmt.Errorf("BSON 文档长度非法: %d", docLen)
	}
	var doc bson.D
	if err := bson.Unmarshal(data[:docLen], &doc); err != nil {
		return nil, 0, err
	}
	return doc, docLen, nil
}

// readCString 读取以 0 结尾的 C 字符串，返回字符串内容与消耗字节数（含结尾 0）。
func readCString(data []byte) (string, int) {
	idx := bytes.IndexByte(data, 0)
	if idx < 0 {
		return string(data), len(data)
	}
	return string(data[:idx]), idx + 1
}
