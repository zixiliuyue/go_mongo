// Package server 的 TCP 服务器实现。
//
// 负责监听连接、限制并发连接数、逐条读取线路协议消息、
// 分发到命令处理器并回写响应。每个连接在独立 goroutine 中处理，
// 通过带缓冲的信号量通道限制最大并发连接数，保证资源可控。
package server

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/auth"
	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/wire"
)

// Server 表示线路协议服务器实例。
type Server struct {
	engine   *engine.Engine
	log      *logger.Logger
	listener net.Listener

	maxConns  int           // 最大并发连接数
	semaphore chan struct{} // 连接信号量，控制并发

	tlsConfig *tls.Config // TLS 配置，nil 表示不启用

	authEnabled bool // 是否启用命令级鉴权（RBAC）；false 时不校验权限

	cursors *cursorManager // 服务端游标管理器，支持 find/getMore 分页

	txns *txnManager // 多文档事务管理器，按会话 lsid 绑定活跃事务

	prof *profiler // 慢查询分析器（system.profile）

	users    *userStore           // 用户与 SCRAM 凭据存储
	sessions *auth.SessionManager // 认证会话/令牌管理
	authConv *authConvManager     // 进行中的 SCRAM 会话状态机管理

	wg     sync.WaitGroup // 等待所有连接处理完成
	mu     sync.Mutex     // 保护 closed 标志
	closed bool           // 服务器是否已关闭
}

// Options 是创建服务器的参数。
type Options struct {
	Engine         *engine.Engine
	Logger         *logger.Logger
	MaxConnections int
	TLSConfig      *tls.Config // TLS 配置，nil 表示纯文本连接
	AuthEnabled    bool        // 是否启用命令级鉴权（RBAC）
}

// New 创建服务器实例。maxConnections<=0 时使用默认值 1000。
func New(opts Options) *Server {
	maxConns := opts.MaxConnections
	if maxConns <= 0 {
		maxConns = 1000
	}
	return &Server{
		engine:      opts.Engine,
		log:         opts.Logger,
		maxConns:    maxConns,
		semaphore:   make(chan struct{}, maxConns),
		tlsConfig:   opts.TLSConfig,
		authEnabled: opts.AuthEnabled,
		cursors:     newCursorManager(),
		txns:        newTxnManager(),
		prof:        newProfiler(),
		users:       newUserStore(opts.Engine),
		sessions:    auth.NewSessionManager(auth.DefaultSessionTTL),
		authConv:    newAuthConvManager(),
	}
}

// Serve 在给定监听地址上启动服务，阻塞直至 Close 被调用或发生致命错误。
// 若配置了 TLSConfig，则以 TLS 加密方式监听，保证传输数据全程加密。
func (s *Server) Serve(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	// 启用 TLS 时，用 tls.NewListener 包装底层 TCP 监听器。
	if s.tlsConfig != nil {
		ln = tls.NewListener(ln, s.tlsConfig)
		s.log.Info("已启用 TLS 加密传输")
	}
	s.listener = ln
	s.log.Info("服务器已启动", "addr", addr, "tls", s.tlsConfig != nil)

	for {
		conn, err := ln.Accept()
		if err != nil {
			// 已关闭时正常退出，其余错误上报。
			if s.isClosed() {
				return nil
			}
			return err
		}
		s.acceptConn(conn)
	}
}

// Addr 返回实际监听地址，便于测试中获取随机端口。
func (s *Server) Addr() net.Addr {
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// acceptConn 通过信号量限制并发，超限时拒绝连接以保护服务器。
func (s *Server) acceptConn(conn net.Conn) {
	select {
	case s.semaphore <- struct{}{}:
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.semaphore }()
			s.handleConn(conn)
		}()
	default:
		// 达到最大连接数，直接关闭以实现背压。
		s.log.Warn("达到最大连接数，拒绝新连接")
		conn.Close()
	}
}

// handleConn 处理单个连接的完整生命周期：循环读消息、分发、回写响应。
func (s *Server) handleConn(conn net.Conn) {
	defer conn.Close()

	// 每个连接持有独立的认证状态；SCRAM 握手成功后被填充。
	cc := &connContext{}

	for {
		msg, err := wire.ReadMessage(conn)
		if err != nil {
			if !errors.Is(err, io.EOF) && !s.isClosed() {
				s.log.Debug("读取消息结束", "err", err)
			}
			return
		}

		if err := s.handleMessage(conn, cc, msg); err != nil {
			s.log.Debug("处理消息失败", "err", err)
			return
		}
	}
}

// handleMessage 根据 opcode 解析请求、分发命令并写回响应。
// 错误日志中携带对端地址，便于排查问题。
func (s *Server) handleMessage(conn net.Conn, cc *connContext, msg *wire.Message) error {
	switch msg.Header.OpCode {
	case wire.OpMsg:
		cmd, err := wire.DecodeOpMsg(msg.Body)
		if err != nil {
			s.log.Error("OP_MSG 解码失败", "err", err, "remote", conn.RemoteAddr())
			return err
		}
		resp := s.dispatch(cc, cmd)
		out, err := wire.EncodeOpMsg(msg.Header.RequestID, resp)
		if err != nil {
			s.log.Error("OP_MSG 编码失败", "err", err)
			return err
		}
		_, err = conn.Write(out)
		if err != nil {
			s.log.Debug("写入响应失败", "err", err, "remote", conn.RemoteAddr())
		}
		return err

	case wire.OpQuery:
		// 旧版握手路径：解析 OP_QUERY 命令并以 OP_REPLY 回应。
		req, err := wire.DecodeOpQuery(msg.Body)
		if err != nil {
			s.log.Error("OP_QUERY 解码失败", "err", err, "remote", conn.RemoteAddr())
			return err
		}
		resp := s.dispatch(cc, req.Query)
		out, err := wire.EncodeOpReply(msg.Header.RequestID, resp)
		if err != nil {
			s.log.Error("OP_REPLY 编码失败", "err", err)
			return err
		}
		_, err = conn.Write(out)
		if err != nil {
			s.log.Debug("写入 OP_REPLY 失败", "err", err, "remote", conn.RemoteAddr())
		}
		return err

	default:
		// 未知 opcode：忽略并保持连接，避免误断连。
		s.log.Debug("收到未知 opcode", "opcode", msg.Header.OpCode, "remote", conn.RemoteAddr())
		return nil
	}
}

// DispatchCommand 是给测试与内嵌调用使用的公开分发入口，直接返回响应文档。
// 使用一个临时连接上下文，等价于未认证连接（鉴权关闭时行为不变）。
func (s *Server) DispatchCommand(cmd bson.D) bson.D {
	return s.dispatch(&connContext{}, cmd)
}

// isClosed 以并发安全的方式读取关闭标志。
func (s *Server) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Close 停止接收新连接并等待在途连接处理完成。
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	if s.listener != nil {
		s.listener.Close()
	}
	s.wg.Wait()
	return nil
}
