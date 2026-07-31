// Package raft 的 TCP 传输深层错误分支覆盖测试。
//
// 借助 netListen/netDialTimeout 注入点与自定义的 net.Listener / net.Conn 桩，
// 确定性触发以下难以自然复现的分支：
//   - serve 的“临时 Accept 错误 → continue 重试”分支；
//   - handleConn 的“请求参数反序列化失败”分支；
//   - Send* 的“请求编码失败”“响应反序列化失败”分支。
package raft

import (
	"encoding/json"
	"net"
	"testing"
	"time"
)

// fakeAddr 是 net.Addr 的最小实现。
type fakeAddr struct{}

func (fakeAddr) Network() string { return "tcp" }
func (fakeAddr) String() string  { return "fake" }

// transientListener 是一个 net.Listener 桩：首次 Accept 返回临时错误（触发 continue），
// 之后阻塞直到 Close 被调用再返回错误（此时 stopCh 已关闭，serve 正常退出）。
type transientListener struct {
	firstDone bool
	closed    chan struct{}
}

func newTransientListener() *transientListener {
	return &transientListener{closed: make(chan struct{})}
}

func (l *transientListener) Accept() (net.Conn, error) {
	if !l.firstDone {
		l.firstDone = true
		return nil, errFail // 首次：临时错误 → serve 走 default:continue
	}
	<-l.closed          // 之后阻塞，直到 Close
	return nil, errFail // 返回错误；此时 stopCh 已关闭 → serve 经 stopCh 分支退出
}

func (l *transientListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

func (l *transientListener) Addr() net.Addr { return fakeAddr{} }

// TestServeTransientAcceptError 覆盖 serve 的临时 Accept 错误 continue 分支。
func TestServeTransientAcceptError(t *testing.T) {
	orig := netListen
	defer func() { netListen = orig }()
	lis := newTransientListener()
	netListen = func(string, string) (net.Listener, error) { return lis, nil }

	tr := NewTCPTransport(":0", nil, &recordingHandler{})
	if err := tr.Start(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	// 给 serve 一点时间处理首次临时错误并进入阻塞。
	time.Sleep(50 * time.Millisecond)
	tr.Stop() // 关闭后 serve 应正常退出
}

// TestHandleConnBadArgs 覆盖 handleConn 中请求参数反序列化失败的两个分支。
func TestHandleConnBadArgs(t *testing.T) {
	addr := freePort(t)
	tr := NewTCPTransport(addr, nil, &recordingHandler{})
	if err := tr.Start(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	defer tr.Stop()

	// RequestVote：Args 是数字而非对象，unmarshal 到结构体失败。
	for _, method := range []string{"RequestVote", "AppendEntries"} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("连接失败: %v", err)
		}
		// Args=123 是合法 JSON（能过外层 Decode），但无法解入 args 结构体。
		_ = json.NewEncoder(conn).Encode(wireRequest{Method: method, Args: json.RawMessage("123")})
		// 服务端应直接关闭连接（无响应）；读取应得到 EOF。
		var resp wireResponse
		_ = json.NewDecoder(conn).Decode(&resp)
		conn.Close()
	}
}

// TestHandleConnOuterDecodeError 覆盖 handleConn 外层 Decode 失败（连接被立即关闭）分支。
func TestHandleConnOuterDecodeError(t *testing.T) {
	addr := freePort(t)
	tr := NewTCPTransport(addr, nil, &recordingHandler{})
	if err := tr.Start(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	defer tr.Stop()

	// 连接后不发送任何数据直接关闭，触发服务端 Decode 出错分支。
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	conn.Close()
	// 给服务端处理时间。
	time.Sleep(50 * time.Millisecond)
}

// TestSendAppendEntriesUnknownPeer 覆盖 SendAppendEntries 的未知节点分支。
func TestSendAppendEntriesUnknownPeer(t *testing.T) {
	tr := NewTCPTransport(":0", map[string]string{}, nil)
	if _, err := tr.SendAppendEntries("missing", &AppendEntriesArgs{}); err == nil {
		t.Fatal("未知节点时 SendAppendEntries 应返回错误")
	}
}

// TestSendRequestVoteDecodeError 覆盖 SendRequestVote 的响应解码失败分支。
func TestSendRequestVoteDecodeError(t *testing.T) {
	addr := freePort(t)
	ln, _ := net.Listen("tcp", addr)
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var req wireRequest
		_ = json.NewDecoder(conn).Decode(&req)
		_, _ = conn.Write([]byte("{ broken")) // 非法 JSON 触发解码错误
	}()

	tr := NewTCPTransport(":0", map[string]string{"n1": addr}, nil)
	if _, err := tr.SendRequestVote("n1", &RequestVoteArgs{}); err == nil {
		t.Fatal("响应解码失败时 SendRequestVote 应返回错误")
	}
}

// TestSendAppendEntriesServerError 覆盖 SendAppendEntries 的服务端错误响应分支。
func TestSendAppendEntriesServerError(t *testing.T) {
	addr := freePort(t)
	ln, _ := net.Listen("tcp", addr)
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var req wireRequest
		_ = json.NewDecoder(conn).Decode(&req)
		_ = json.NewEncoder(conn).Encode(wireResponse{Error: "服务端故障"})
	}()

	tr := NewTCPTransport(":0", map[string]string{"n1": addr}, nil)
	if _, err := tr.SendAppendEntries("n1", &AppendEntriesArgs{}); err == nil {
		t.Fatal("服务端错误响应时 SendAppendEntries 应返回错误")
	}
}

// errConn 是 net.Conn 桩：Write 始终失败，用于触发客户端“请求编码失败”分支。
type errConn struct{}

func (errConn) Read(b []byte) (int, error)         { return 0, errFail }
func (errConn) Write(b []byte) (int, error)        { return 0, errFail }
func (errConn) Close() error                       { return nil }
func (errConn) LocalAddr() net.Addr                { return fakeAddr{} }
func (errConn) RemoteAddr() net.Addr               { return fakeAddr{} }
func (errConn) SetDeadline(t time.Time) error      { return nil }
func (errConn) SetReadDeadline(t time.Time) error  { return nil }
func (errConn) SetWriteDeadline(t time.Time) error { return nil }

// TestSendEncodeError 覆盖 Send* 的“请求编码失败”分支。
func TestSendEncodeError(t *testing.T) {
	orig := netDialTimeout
	defer func() { netDialTimeout = orig }()
	netDialTimeout = func(string, string, time.Duration) (net.Conn, error) { return errConn{}, nil }

	tr := NewTCPTransport(":0", map[string]string{"n1": "x:1"}, nil)
	if _, err := tr.SendRequestVote("n1", &RequestVoteArgs{}); err == nil {
		t.Fatal("编码失败时 SendRequestVote 应返回错误")
	}
	if _, err := tr.SendAppendEntries("n1", &AppendEntriesArgs{}); err == nil {
		t.Fatal("编码失败时 SendAppendEntries 应返回错误")
	}
}

// TestSendReplyUnmarshalError 覆盖 Send* 的“响应体反序列化失败”分支。
func TestSendReplyUnmarshalError(t *testing.T) {
	addr := freePort(t)
	ln, _ := net.Listen("tcp", addr)
	defer ln.Close()
	// 服务端对每个连接回一个 Reply 为“字符串”的响应（无法解入 reply 结构体）。
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req wireRequest
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				// Reply 是 JSON 字符串，解入结构体会失败。
				_ = json.NewEncoder(c).Encode(wireResponse{Reply: json.RawMessage(`"not-a-struct"`)})
			}(conn)
		}
	}()

	tr := NewTCPTransport(":0", map[string]string{"n1": addr}, nil)
	if _, err := tr.SendRequestVote("n1", &RequestVoteArgs{}); err == nil {
		t.Fatal("响应解析失败时 SendRequestVote 应返回错误")
	}
	if _, err := tr.SendAppendEntries("n1", &AppendEntriesArgs{}); err == nil {
		t.Fatal("响应解析失败时 SendAppendEntries 应返回错误")
	}
}
