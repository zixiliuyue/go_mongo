package wire

import (
	"bytes"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestOpMsgRoundTrip 验证 OP_MSG 编码后能被正确解码。
func TestOpMsgRoundTrip(t *testing.T) {
	cmd := bson.D{
		{Key: "find", Value: "users"},
		{Key: "$db", Value: "test"},
	}
	encoded, err := EncodeOpMsg(42, cmd)
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}

	// 从编码结果读取完整消息。
	msg, err := ReadMessage(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("读取消息失败: %v", err)
	}
	if msg.Header.OpCode != OpMsg || msg.Header.ResponseTo != 42 {
		t.Errorf("头部字段错误: %+v", msg.Header)
	}

	decoded, err := DecodeOpMsg(msg.Body)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if decoded[0].Key != "find" || decoded[0].Value != "users" {
		t.Errorf("解码命令错误: %+v", decoded)
	}
}

// TestOpMsgDocumentSequence 验证 kind=1 文档序列被合并进命令文档。
func TestOpMsgDocumentSequence(t *testing.T) {
	// 手工构造带文档序列的 OP_MSG 负载。
	body := buildOpMsgWithSequence(t)
	decoded, err := DecodeOpMsg(body)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	// 合并后应包含 documents 字段。
	var found bool
	for _, e := range decoded {
		if e.Key == "documents" {
			found = true
			arr, ok := e.Value.(bson.A)
			if !ok || len(arr) != 2 {
				t.Errorf("documents 序列应含 2 个文档: %+v", e.Value)
			}
		}
	}
	if !found {
		t.Error("期望合并出 documents 字段")
	}
}

// buildOpMsgWithSequence 构造一个包含 body section 与 document sequence 的负载。
func buildOpMsgWithSequence(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 0}) // flagBits

	// body section: {insert: "c", $db: "test"}
	bodyDoc, _ := bson.Marshal(bson.D{{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"}})
	buf.WriteByte(0)
	buf.Write(bodyDoc)

	// document sequence section: identifier=documents, 两个文档
	doc1, _ := bson.Marshal(bson.M{"a": 1})
	doc2, _ := bson.Marshal(bson.M{"a": 2})
	identifier := append([]byte("documents"), 0)
	secContent := append(identifier, doc1...)
	secContent = append(secContent, doc2...)
	secSize := 4 + len(secContent)

	buf.WriteByte(1)
	sizeBuf := []byte{byte(secSize), byte(secSize >> 8), byte(secSize >> 16), byte(secSize >> 24)}
	buf.Write(sizeBuf)
	buf.Write(secContent)
	return buf.Bytes()
}

// TestOpQueryRoundTrip 验证 OP_QUERY 解析与 OP_REPLY 编码。
func TestOpQueryRoundTrip(t *testing.T) {
	// 构造 OP_QUERY 负载：flags + cstring + skip + return + query。
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 0}) // flags
	buf.WriteString("admin.$cmd")
	buf.WriteByte(0)                          // cstring 结尾
	buf.Write([]byte{0, 0, 0, 0, 0, 0, 0, 0}) // skip + return
	q, _ := bson.Marshal(bson.D{{Key: "isMaster", Value: 1}})
	buf.Write(q)

	req, err := DecodeOpQuery(buf.Bytes())
	if err != nil {
		t.Fatalf("解析 OP_QUERY 失败: %v", err)
	}
	if req.FullCollectionName != "admin.$cmd" {
		t.Errorf("集合名错误: %s", req.FullCollectionName)
	}

	// 编码 OP_REPLY 并读回。
	reply, err := EncodeOpReply(7, bson.D{{Key: "ok", Value: 1.0}})
	if err != nil {
		t.Fatalf("编码 OP_REPLY 失败: %v", err)
	}
	msg, err := ReadMessage(bytes.NewReader(reply))
	if err != nil || msg.Header.OpCode != OpReply || msg.Header.ResponseTo != 7 {
		t.Errorf("OP_REPLY 头部错误: %+v err=%v", msg.Header, err)
	}
}

// TestReadMessageInvalidLength 验证非法长度被拒绝。
func TestReadMessageInvalidLength(t *testing.T) {
	// messageLength 声明为 4（小于头部长度），应报错。
	bad := []byte{4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xdd, 0x07, 0, 0}
	if _, err := ReadMessage(bytes.NewReader(bad)); err == nil {
		t.Error("期望非法消息长度报错")
	}
}

// TestDecodeOpMsgTooShort 验证过短负载报错。
func TestDecodeOpMsgTooShort(t *testing.T) {
	if _, err := DecodeOpMsg([]byte{0, 0}); err == nil {
		t.Error("期望过短负载报错")
	}
}

// TestReadBSONDocInvalidLength 验证 readBSONDoc 的非法长度分支。
func TestReadBSONDocInvalidLength(t *testing.T) {
	// docLen < 5：前 4 字节声明长度为 3。
	data := []byte{3, 0, 0, 0}
	if _, _, err := readBSONDoc(data); err == nil {
		t.Error("期望 docLen<5 时报错")
	}

	// docLen > len(data)：前 4 字节声明长度为 100（超出实际数据长度）。
	data2 := []byte{100, 0, 0, 0, 1, 2, 3}
	if _, _, err := readBSONDoc(data2); err == nil {
		t.Error("期望 docLen>len(data) 时报错")
	}
}
