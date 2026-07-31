// Package raft 的错误分支覆盖测试。
//
// 通过替换包级注入点（seam）确定性地触发文件写盘、序列化、网络监听/拨号等
// 在正常环境几乎不可复现的错误路径，从而对错误处理逻辑实现完整覆盖。
//
// 测试策略：每个用例临时替换某个 seam 为“返回错误的桩”，断言被测函数正确地
// 传播错误；用例结束后通过 defer 恢复原实现，避免相互污染。
package raft

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"testing"
	"time"
)

// errFail 是测试用的哨兵错误。
var errFail = errors.New("注入的故障")

// failWriteCloser 是一个可编程失败的临时文件句柄桩。
type failWriteCloser struct {
	writeErr error
	syncErr  error
	closeErr error
}

func (f *failWriteCloser) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}
func (f *failWriteCloser) Sync() error  { return f.syncErr }
func (f *failWriteCloser) Close() error { return f.closeErr }

// TestNewFileStorageMkdirError 覆盖 NewFileStorage 的 MkdirAll 失败分支。
func TestNewFileStorageMkdirError(t *testing.T) {
	orig := osMkdirAll
	defer func() { osMkdirAll = orig }()
	osMkdirAll = func(string, os.FileMode) error { return errFail }

	if _, err := NewFileStorage("/whatever"); err == nil {
		t.Fatal("MkdirAll 失败时 NewFileStorage 应返回错误")
	}
}

// TestSaveMarshalError 覆盖 Save 的 json.Marshal 失败分支。
func TestSaveMarshalError(t *testing.T) {
	orig := jsonMarshalState
	defer func() { jsonMarshalState = orig }()
	jsonMarshalState = func(any) ([]byte, error) { return nil, errFail }

	fs, _ := NewFileStorage(t.TempDir())
	if err := fs.Save(PersistentState{}); err == nil {
		t.Fatal("Marshal 失败时 Save 应返回错误")
	}
}

// TestSaveOpenError 覆盖 Save 的打开临时文件失败分支。
func TestSaveOpenError(t *testing.T) {
	orig := openTempFileFn
	defer func() { openTempFileFn = orig }()
	openTempFileFn = func(string) (syncWriteCloser, error) { return nil, errFail }

	fs, _ := NewFileStorage(t.TempDir())
	if err := fs.Save(PersistentState{}); err == nil {
		t.Fatal("打开临时文件失败时 Save 应返回错误")
	}
}

// TestSaveWriteError 覆盖 Save 的 Write 失败分支。
func TestSaveWriteError(t *testing.T) {
	orig := openTempFileFn
	defer func() { openTempFileFn = orig }()
	openTempFileFn = func(string) (syncWriteCloser, error) {
		return &failWriteCloser{writeErr: errFail}, nil
	}
	fs, _ := NewFileStorage(t.TempDir())
	if err := fs.Save(PersistentState{}); err == nil {
		t.Fatal("Write 失败时 Save 应返回错误")
	}
}

// TestSaveSyncError 覆盖 Save 的 Sync 失败分支。
func TestSaveSyncError(t *testing.T) {
	orig := openTempFileFn
	defer func() { openTempFileFn = orig }()
	openTempFileFn = func(string) (syncWriteCloser, error) {
		return &failWriteCloser{syncErr: errFail}, nil
	}
	fs, _ := NewFileStorage(t.TempDir())
	if err := fs.Save(PersistentState{}); err == nil {
		t.Fatal("Sync 失败时 Save 应返回错误")
	}
}

// TestSaveCloseError 覆盖 Save 的 Close 失败分支。
func TestSaveCloseError(t *testing.T) {
	orig := openTempFileFn
	defer func() { openTempFileFn = orig }()
	openTempFileFn = func(string) (syncWriteCloser, error) {
		return &failWriteCloser{closeErr: errFail}, nil
	}
	fs, _ := NewFileStorage(t.TempDir())
	if err := fs.Save(PersistentState{}); err == nil {
		t.Fatal("Close 失败时 Save 应返回错误")
	}
}

// TestSaveRenameError 覆盖 Save 的 Rename 失败分支。
func TestSaveRenameError(t *testing.T) {
	orig := osRename
	defer func() { osRename = orig }()
	osRename = func(string, string) error { return errFail }

	fs, _ := NewFileStorage(t.TempDir())
	if err := fs.Save(PersistentState{CurrentTerm: 1}); err == nil {
		t.Fatal("Rename 失败时 Save 应返回错误")
	}
}

// TestLoadReadError 覆盖 Load 的“非 NotExist 读取错误”分支。
func TestLoadReadError(t *testing.T) {
	orig := osReadFile
	defer func() { osReadFile = orig }()
	osReadFile = func(string) ([]byte, error) { return nil, errFail }

	fs, _ := NewFileStorage(t.TempDir())
	if _, _, err := fs.Load(); err == nil {
		t.Fatal("读取错误时 Load 应返回错误")
	}
}

// TestLoadUnmarshalError 覆盖 Load 的 JSON 反序列化失败分支。
func TestLoadUnmarshalError(t *testing.T) {
	dir := t.TempDir()
	fs, _ := NewFileStorage(dir)
	// 写入非法 JSON。
	if err := os.WriteFile(fs.path, []byte("{ not valid json"), 0o644); err != nil {
		t.Fatalf("写非法文件失败: %v", err)
	}
	if _, _, err := fs.Load(); err == nil {
		t.Fatal("非法 JSON 时 Load 应返回错误")
	}
}

// TestTCPStartListenError 覆盖 Start 的 net.Listen 失败分支。
func TestTCPStartListenError(t *testing.T) {
	orig := netListen
	defer func() { netListen = orig }()
	netListen = func(string, string) (net.Listener, error) { return nil, errFail }

	tr := NewTCPTransport(":0", nil, nil)
	if err := tr.Start(); err == nil {
		t.Fatal("监听失败时 Start 应返回错误")
	}
}

// TestTCPSendDialError 覆盖 Send*(拨号失败)分支。
func TestTCPSendDialError(t *testing.T) {
	orig := netDialTimeout
	defer func() { netDialTimeout = orig }()
	netDialTimeout = func(string, string, time.Duration) (net.Conn, error) { return nil, errFail }

	tr := NewTCPTransport(":0", map[string]string{"n1": "x:1"}, nil)
	if _, err := tr.SendRequestVote("n1", &RequestVoteArgs{}); err == nil {
		t.Fatal("拨号失败时 SendRequestVote 应返回错误")
	}
	if _, err := tr.SendAppendEntries("n1", &AppendEntriesArgs{}); err == nil {
		t.Fatal("拨号失败时 SendAppendEntries 应返回错误")
	}
}

// TestTCPHandleConnUnknownMethod 覆盖 handleConn 的“未知方法”分支。
func TestTCPHandleConnUnknownMethod(t *testing.T) {
	addr := freePort(t)
	tr := NewTCPTransport(addr, nil, &recordingHandler{})
	if err := tr.Start(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	defer tr.Stop()

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer conn.Close()
	// 发送未知方法。
	_ = json.NewEncoder(conn).Encode(wireRequest{Method: "Bogus"})
	var resp wireResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("读取响应失败: %v", err)
	}
	if resp.Error == "" {
		t.Fatal("未知方法应返回错误响应")
	}
}

// TestTCPHandleConnServesRPC 覆盖 handleConn 的 RequestVote/AppendEntries 正常分支。
func TestTCPHandleConnServesRPC(t *testing.T) {
	addr := freePort(t)
	handler := &recordingHandler{
		voteReply:   &RequestVoteReply{Term: 1, VoteGranted: true},
		appendReply: &AppendEntriesReply{Term: 1, Success: true, MatchIndex: 2},
	}
	tr := NewTCPTransport(addr, map[string]string{"self": addr}, handler)
	if err := tr.Start(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	defer tr.Stop()

	// 通过客户端 API 走一遍完整 RPC（覆盖 Send* 的成功路径 + handleConn 分支）。
	vr, err := tr.SendRequestVote("self", &RequestVoteArgs{Term: 1, CandidateID: "c"})
	if err != nil || !vr.VoteGranted {
		t.Fatalf("RequestVote 应成功: %+v err=%v", vr, err)
	}
	ar, err := tr.SendAppendEntries("self", &AppendEntriesArgs{Term: 1, LeaderID: "l"})
	if err != nil || !ar.Success || ar.MatchIndex != 2 {
		t.Fatalf("AppendEntries 应成功: %+v err=%v", ar, err)
	}
}

// TestTCPSendServerError 覆盖 Send* 的“服务端返回错误响应”分支。
func TestTCPSendServerError(t *testing.T) {
	addr := freePort(t)
	// handler 为 nil 会导致 handleConn 里未知方法或处理 panic；这里用未知方法路径已覆盖。
	// 本用例用一个总是回错误的服务端：直接手工起一个 TCP echo 服务返回 error 响应。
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
	if _, err := tr.SendRequestVote("n1", &RequestVoteArgs{}); err == nil {
		t.Fatal("服务端返回错误响应时 Send 应返回错误")
	}
}

// TestTCPSendDecodeError 覆盖 Send* 的“响应解码失败”分支。
func TestTCPSendDecodeError(t *testing.T) {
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
		// 返回非法 JSON，触发客户端解码错误。
		_, _ = conn.Write([]byte("{ broken"))
	}()

	tr := NewTCPTransport(":0", map[string]string{"n1": addr}, nil)
	if _, err := tr.SendAppendEntries("n1", &AppendEntriesArgs{}); err == nil {
		t.Fatal("响应解码失败时 Send 应返回错误")
	}
}

// recordingHandler 是 rpcHandler 的测试实现，返回预置响应。
type recordingHandler struct {
	voteReply   *RequestVoteReply
	appendReply *AppendEntriesReply
}

func (h *recordingHandler) handleRequestVote(args *RequestVoteArgs) *RequestVoteReply {
	if h.voteReply != nil {
		return h.voteReply
	}
	return &RequestVoteReply{}
}
func (h *recordingHandler) handleAppendEntries(args *AppendEntriesArgs) *AppendEntriesReply {
	if h.appendReply != nil {
		return h.appendReply
	}
	return &AppendEntriesReply{}
}
