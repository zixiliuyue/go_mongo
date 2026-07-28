package server

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
	"github.com/gomongo/godb/internal/wire"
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

// TestServerTLSIntegration 启动启用 TLS 的服务器，并用 TLS 客户端完成加密交互，
// 覆盖 Serve 中的 tls.NewListener 加密路径。
func TestServerTLSIntegration(t *testing.T) {
	cert, pool := generateTestCert(t)

	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	srv := New(Options{
		Engine:         engine.New(store, nil),
		Logger:         logger.New("error", "text"),
		MaxConnections: 10,
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		},
	})
	go func() { _ = srv.Serve("127.0.0.1:0") }()
	defer srv.Close()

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

	// 使用 TLS 客户端连接。
	conn, err := tls.Dial("tcp", addr.String(), &tls.Config{
		RootCAs:    pool,
		ServerName: "localhost",
		MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("TLS 连接失败: %v", err)
	}
	defer conn.Close()

	// 通过加密连接发送 insert 命令。
	insertCmd := bson.D{
		{Key: "insert", Value: "users"},
		{Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "name", Value: "secure"}}}},
	}
	sendAndCheck(t, conn, insertCmd, "n", int32(1))
}

// generateTestCert 生成一张用于测试的自签名证书（SAN=localhost），
// 返回服务端证书与包含该证书的客户端 CA 池。
func generateTestCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("生成证书失败: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("加载证书对失败: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	return cert, pool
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
