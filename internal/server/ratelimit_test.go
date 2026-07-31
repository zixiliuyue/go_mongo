// Package server 的 per-connection 速率限制测试。
package server

import (
	"bytes"
	"net"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
	"github.com/gomongo/godb/internal/wire"
)

// startRateLimitServer 启动一个开启了 per-conn 限流（burst=1, rate=1）的服务器。
func startRateLimitServer(t *testing.T) (addr string, cleanup func()) {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	srv := New(Options{
		Engine:  engine.New(store, nil),
		Logger:  logger.New("error", "text"),
		OpBurst: 1, // 容量 1，便于快速耗尽
		OpRate:  1, // 1 ops/sec 慢速补充
	})
	go func() { _ = srv.Serve("127.0.0.1:0") }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if a := srv.Addr(); a != nil {
			addr = a.String()
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if addr == "" {
		t.Fatal("服务器未就绪")
	}
	return addr, func() {
		srv.Close()
		store.Close()
	}
}

// TestRateLimitRejectsBurst 验证 per-connection 突发超限后被拒绝。
func TestRateLimitRejectsBurst(t *testing.T) {
	addr, cleanup := startRateLimitServer(t)
	defer cleanup()

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("拨号失败: %v", err)
	}
	defer conn.Close()

	// 第 1 次 ping 应成功（消耗桶中唯一令牌）。
	if !sendPingAndExpectOK(t, conn, 1) {
		t.Fatal("首次 ping 应成功")
	}
	// 立即第 2 次：桶已空，应被限流（收到错误响应）。
	if sendPingAndExpectOK(t, conn, 2) {
		t.Fatal("突发超限的第二次 ping 应被限流")
	}
}

// sendPingAndExpectOK 发送一次 ping 命令并断言响应 ok==1。
// 返回 true 表示成功（消耗令牌），false 表示被限流。
func sendPingAndExpectOK(t *testing.T, conn net.Conn, reqID int32) bool {
	t.Helper()
	cmd := bson.D{{Key: "ping", Value: 1}, {Key: "$db", Value: "admin"}}
	body, err := wire.EncodeOpMsg(reqID, cmd)
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	if _, err := conn.Write(body); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	// 设置读超时避免被挂起。
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := wire.ReadMessage(conn)
	if err != nil {
		t.Fatalf("读取响应失败: %v", err)
	}
	resp, err := wire.DecodeOpMsg(msg.Body)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	// 响应中应有 errmsg=rate limit exceeded，或 ok=0 视为限流。
	for _, e := range resp {
		if e.Key == "errmsg" {
			if s, _ := e.Value.(string); bytes.Contains([]byte(s), []byte("rate limit")) {
				return false
			}
		}
		if e.Key == "ok" {
			if v, _ := e.Value.(float64); v == 0.0 {
				return false
			}
		}
	}
	return true
}
