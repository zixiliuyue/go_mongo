package server

import (
	"bytes"
	"net"
	"testing"
	"time"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
	"github.com/gomongo/godb/internal/wire"
	"go.mongodb.org/mongo-driver/bson"
)

// TestServerTCPIntegration 启动真实 TCP 服务器并通过线路协议交互，
// 覆盖 Serve/handleConn/handleMessage 等网络处理路径。
func TestServerTCPIntegration(t *testing.T) {
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	srv := New(Options{
		Engine:         engine.New(store, nil),
		Logger:         logger.New("error", "text"),
		MaxConnections: 10,
	})

	// 监听随机端口，后台启动服务。
	go func() { _ = srv.Serve("127.0.0.1:0") }()
	defer srv.Close()

	// 等待监听地址就绪。
	var addr net.Addr
	for i := 0; i < 100; i++ {
		if addr = srv.Addr(); addr != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if addr == nil {
		t.Fatal("服务器未能在预期时间内启动")
	}

	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatalf("连接服务器失败: %v", err)
	}
	defer conn.Close()

	// 发送 insert 命令。
	insertCmd := bson.D{
		{Key: "insert", Value: "users"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "name", Value: "alice"}}}},
	}
	sendAndCheck(t, conn, insertCmd, "n", int32(1))

	// 发送 find 命令并验证有响应。
	findCmd := bson.D{
		{Key: "find", Value: "users"},
		{Key: "$db", Value: "test"},
		{Key: "filter", Value: bson.D{}},
	}
	req, _ := wire.EncodeOpMsg(2, findCmd)
	if _, err := conn.Write(req); err != nil {
		t.Fatalf("写入 find 失败: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := wire.ReadMessage(conn)
	if err != nil {
		t.Fatalf("读取 find 响应失败: %v", err)
	}
	resp, _ := wire.DecodeOpMsg(msg.Body)
	if respValue(resp, "ok") != 1.0 {
		t.Errorf("find 响应异常: %+v", resp)
	}
}

// sendAndCheck 发送命令并断言响应中某字段的值。
func sendAndCheck(t *testing.T, conn net.Conn, cmd bson.D, key string, want any) {
	t.Helper()
	req, _ := wire.EncodeOpMsg(1, cmd)
	if _, err := conn.Write(req); err != nil {
		t.Fatalf("写入命令失败: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := wire.ReadMessage(conn)
	if err != nil {
		t.Fatalf("读取响应失败: %v", err)
	}
	resp, err := wire.DecodeOpMsg(msg.Body)
	if err != nil {
		t.Fatalf("解码响应失败: %v", err)
	}
	if got := respValue(resp, key); got != want {
		t.Errorf("响应字段 %s=%v, 期望 %v", key, got, want)
	}
}

// TestServerOpQueryHandshake 验证通过 OP_QUERY 完成 isMaster 握手。
func TestServerOpQueryHandshake(t *testing.T) {
	store, _ := storage.Open(storage.Options{Dir: t.TempDir()})
	defer store.Close()
	srv := New(Options{Engine: engine.New(store, nil), Logger: logger.New("error", "text")})
	go func() { _ = srv.Serve("127.0.0.1:0") }()
	defer srv.Close()

	var addr net.Addr
	for i := 0; i < 100; i++ {
		if addr = srv.Addr(); addr != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// 构造 OP_QUERY isMaster 请求。
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 0})
	buf.WriteString("admin.$cmd")
	buf.WriteByte(0)
	buf.Write([]byte{0, 0, 0, 0, 0, 0, 0, 0})
	q, _ := bson.Marshal(bson.D{{Key: "isMaster", Value: 1}})
	buf.Write(q)

	payload := buf.Bytes()
	total := 16 + len(payload)
	head := make([]byte, 16)
	head[0] = byte(total)
	head[1] = byte(total >> 8)
	// requestID
	head[4] = 9
	// opcode 2004 (OP_QUERY) = 0x07D4
	head[12] = 0xD4
	head[13] = 0x07
	conn.Write(append(head, payload...))

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := wire.ReadMessage(conn)
	if err != nil {
		t.Fatalf("读取握手响应失败: %v", err)
	}
	if msg.Header.OpCode != wire.OpReply {
		t.Errorf("期望 OP_REPLY 响应, 实际 opcode=%d", msg.Header.OpCode)
	}
}
