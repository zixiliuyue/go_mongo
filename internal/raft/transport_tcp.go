// Package raft 的 TCP 网络传输实现，提供跨节点 RPC 通信。
//
// TCPTransport 通过 TCP 连接将 Raft RPC（RequestVote / AppendEntries）
// 编码为 JSON 并在节点间传输。每个节点运行一个 TCP 服务端（由 Start 启动），
// 接收来自其他节点的 RPC 请求并调用本地 rpcHandler 处理，同时作为客户端向
// 其他节点发起 RPC 调用。
//
// 通信模型：
//   - 单次 RPC = 一次 TCP 连接（短连接，无需连接池）；
//   - 请求/响应均为 JSON 编码，每行一个 JSON 对象（用 json.Decoder 按帧读取）；
//   - 连接超时 3 秒，目标不可达（进程宕机/网络中断）返回 error。
//
// 使用方式：
//
//	transport := raft.NewTCPTransport(":9000", peerAddresses, node)
//	if err := transport.Start(); err != nil { ... }
//	defer transport.Stop()
package raft

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// netListen / netDialTimeout 是网络操作的注入点（seam），生产环境指向标准库；
// 测试可替换以确定性地触发监听失败、拨号失败等错误分支。
var (
	netListen      = net.Listen
	netDialTimeout = net.DialTimeout
)

// wireRequest 是 TCP 传输的请求线格式。
type wireRequest struct {
	Method string          `json:"method"` // "RequestVote" 或 "AppendEntries"
	Args   json.RawMessage `json:"args"`   // 方法参数的 JSON 字节
}

// wireResponse 是 TCP 传输的响应线格式。
type wireResponse struct {
	Reply json.RawMessage `json:"reply,omitempty"` // 响应数据的 JSON 字节
	Error string          `json:"error,omitempty"` // 错误字符串（非空时表示处理失败）
}

// rpcDialTimeout 是 TCP 拨号超时时间。
const rpcDialTimeout = 3 * time.Second

// TCPTransport 实现 Transport 接口，通过 TCP 连接在各节点间传输 Raft RPC。
type TCPTransport struct {
	mu        sync.Mutex
	addr      string
	peerAddrs map[string]string // 节点 ID -> "host:port"
	handler   rpcHandler
	listener  net.Listener
	started   bool
	stopCh    chan struct{}
	wg        sync.WaitGroup
}

// NewTCPTransport 创建一个 TCP 传输实例。
//
// 参数：
//   - addr: 本节点的 TCP 监听地址（如 ":9000"）；
//   - peerAddrs: 其他节点的地址映射（节点 ID -> "host:port"）；
//   - handler: 收到的 RPC 请求由该处理者应答（通常传入当前 *Node）。
func NewTCPTransport(addr string, peerAddrs map[string]string, handler rpcHandler) *TCPTransport {
	return &TCPTransport{
		addr:      addr,
		peerAddrs: peerAddrs,
		handler:   handler,
		stopCh:    make(chan struct{}),
	}
}

// Start 启动 TCP 服务端监听，开始接受 RPC 请求。
func (t *TCPTransport) Start() error {
	ln, err := netListen("tcp", t.addr)
	if err != nil {
		return fmt.Errorf("raft TCP 监听 %s 失败: %w", t.addr, err)
	}
	t.listener = ln
	t.started = true
	t.wg.Add(1)
	go t.serve()
	return nil
}

// Stop 停止 TCP 服务端，关闭监听器并等待正在处理的连接完成。
func (t *TCPTransport) Stop() {
	t.mu.Lock()
	started := t.started
	if t.started {
		t.started = false
		close(t.stopCh)
	}
	t.mu.Unlock()
	if !started {
		return
	}
	if t.listener != nil {
		_ = t.listener.Close()
	}
	t.wg.Wait()
}

// serve 是 TCP 服务端的主循环：接受新连接并为每个连接启动 goroutine 处理。
func (t *TCPTransport) serve() {
	defer t.wg.Done()
	for {
		conn, err := t.listener.Accept()
		if err != nil {
			select {
			case <-t.stopCh:
				return // 停止信号，正常退出
			default:
				continue // 临时错误，继续接受
			}
		}
		t.wg.Add(1)
		go t.handleConn(conn)
	}
}

// handleConn 处理单个 TCP 连接上的 RPC 请求。
func (t *TCPTransport) handleConn(conn net.Conn) {
	defer conn.Close()
	defer t.wg.Done()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	var req wireRequest
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}

	var replyBytes []byte
	switch req.Method {
	case "RequestVote":
		var args RequestVoteArgs
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return
		}
		reply := t.handler.handleRequestVote(&args)
		replyBytes, _ = json.Marshal(reply)
	case "AppendEntries":
		var args AppendEntriesArgs
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return
		}
		reply := t.handler.handleAppendEntries(&args)
		replyBytes, _ = json.Marshal(reply)
	default:
		_ = json.NewEncoder(conn).Encode(wireResponse{Error: "未知方法: " + req.Method})
		return
	}

	_ = json.NewEncoder(conn).Encode(wireResponse{Reply: replyBytes})
}

// ---- Transport 接口实现 ----

// SendRequestVote 向目标节点发送 RequestVote RPC。实现 Transport 接口。
func (t *TCPTransport) SendRequestVote(target string, args *RequestVoteArgs) (*RequestVoteReply, error) {
	addr, ok := t.peerAddrs[target]
	if !ok {
		return nil, fmt.Errorf("raft: 未知节点 %s", target)
	}
	conn, err := netDialTimeout("tcp", addr, rpcDialTimeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	argsBytes, _ := json.Marshal(args)
	req := wireRequest{Method: "RequestVote", Args: argsBytes}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}

	var resp wireResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	var reply RequestVoteReply
	if err := json.Unmarshal(resp.Reply, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

// SendAppendEntries 向目标节点发送 AppendEntries RPC。实现 Transport 接口。
func (t *TCPTransport) SendAppendEntries(target string, args *AppendEntriesArgs) (*AppendEntriesReply, error) {
	addr, ok := t.peerAddrs[target]
	if !ok {
		return nil, fmt.Errorf("raft: 未知节点 %s", target)
	}
	conn, err := netDialTimeout("tcp", addr, rpcDialTimeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	argsBytes, _ := json.Marshal(args)
	req := wireRequest{Method: "AppendEntries", Args: argsBytes}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}

	var resp wireResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	var reply AppendEntriesReply
	if err := json.Unmarshal(resp.Reply, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}
