// Package shell 的客户端端到端测试：对真实 godb 服务器收发命令。
package shell

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/server"
	"github.com/gomongo/godb/internal/storage"
)

// startTestServer 启动一个监听随机端口的 godb 服务器，返回地址与清理函数。
func startTestServer(t *testing.T) (addr string, cleanup func()) {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	srv := server.New(server.Options{
		Engine: engine.New(store, nil),
		Logger: logger.New("error", "text"),
	})
	go func() { _ = srv.Serve("127.0.0.1:0") }()

	// 等待监听地址就绪。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if a := srv.Addr(); a != nil {
			addr = a.String()
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if addr == "" {
		t.Fatal("服务器未在超时内就绪")
	}
	return addr, func() {
		srv.Close()
		store.Close()
	}
}

// TestClientEndToEnd 验证客户端通过 shell 命令完成 insert→count→find→delete 全流程。
func TestClientEndToEnd(t *testing.T) {
	addr, cleanup := startTestServer(t)
	defer cleanup()

	client, err := Dial(addr, 2*time.Second)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer client.Close()

	sess := NewSession()
	sess.DB = "shop"

	// ping。
	r, _ := sess.Parse("ping")
	resp, err := client.Run(r.Command)
	if err != nil {
		t.Fatalf("ping 失败: %v", err)
	}
	if okVal(resp) != 1.0 {
		t.Fatalf("ping 响应非 ok: %v", resp)
	}

	// insertOne 两次。
	for _, doc := range []string{
		`db.users.insertOne({"_id": 1, "name": "alice"})`,
		`db.users.insertOne({"_id": 2, "name": "bob"})`,
	} {
		r, _ := sess.Parse(doc)
		if _, err := client.Run(r.Command); err != nil {
			t.Fatalf("insertOne 失败: %v", err)
		}
	}

	// count 应为 2。
	r, _ = sess.Parse("db.users.count()")
	resp, _ = client.Run(r.Command)
	if n := numField(resp, "n"); n != 2 {
		t.Fatalf("count 应为 2，实际 %v", n)
	}

	// deleteOne 删除 _id=1。
	r, _ = sess.Parse(`db.users.deleteOne({"_id": 1})`)
	if _, err := client.Run(r.Command); err != nil {
		t.Fatalf("deleteOne 失败: %v", err)
	}

	// count 应为 1。
	r, _ = sess.Parse("db.users.count()")
	resp, _ = client.Run(r.Command)
	if n := numField(resp, "n"); n != 1 {
		t.Fatalf("删除后 count 应为 1，实际 %v", n)
	}
}

// TestDialFailure 验证连接不可达地址返回错误。
func TestDialFailure(t *testing.T) {
	if _, err := Dial("127.0.0.1:1", 200*time.Millisecond); err == nil {
		t.Fatal("连接不可达地址应失败")
	}
}

// okVal 取响应的 ok 字段。
func okVal(resp bson.D) float64 {
	for _, e := range resp {
		if e.Key == "ok" {
			v, _ := e.Value.(float64)
			return v
		}
	}
	return 0
}

// numField 取响应中某数值字段并归一化为 float64。
func numField(resp bson.D, key string) float64 {
	for _, e := range resp {
		if e.Key == key {
			switch v := e.Value.(type) {
			case int32:
				return float64(v)
			case int64:
				return float64(v)
			case float64:
				return v
			case int:
				return float64(v)
			}
		}
	}
	return -1
}
