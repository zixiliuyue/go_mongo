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
	"github.com/gomongo/godb/internal/ratelimit"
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

	// slowQueryMS 是慢查询日志阈值（毫秒）：命令耗时超过它即写入结构化日志（Warn），
	// 独立于分析器（system.profile）。<=0 表示关闭慢查询日志。对齐 MongoDB 始终记录
	// 慢查询到 mongod 日志的行为，便于运维在不开启 profiling 时也能发现慢命令。
	slowQueryMS int64

	// traceEnabled 控制是否对每条命令做分布式追踪（生成 span 树并以 debug 日志导出）。
	// 默认关闭，避免为常规负载引入额外开销；排障时可开启定位跨层耗时。
	traceEnabled bool

	// opLimiter 是 per-connection 的令牌桶（cap=burst，rate=ops/sec）；nil 表示未启用。
	// 在 handleConn 中为每条新连接创建独立实例，耗尽时拒绝该连接的后续命令。
	opLimiter *ratelimit.Limiter
	opBurst   int
	opRate    int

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
	SlowQueryMS    int64       // 慢查询日志阈值（毫秒）；<=0 关闭，默认 100
	TraceEnabled   bool        // 是否对每条命令做分布式追踪（默认关闭）
	OpBurst        int         // per-connection 令牌桶容量（突发上限）；<=0 关闭限流
	OpRate         int         // per-connection 每秒补充令牌数（限流速率）
}

// New 创建服务器实例。maxConnections<=0 时使用默认值 1000。
func New(opts Options) *Server {
	maxConns := opts.MaxConnections
	if maxConns <= 0 {
		maxConns = 1000
	}
	slowMS := opts.SlowQueryMS
	if slowMS == 0 {
		slowMS = defaultSlowMS // 未显式配置时用默认 100ms
	}
	return &Server{
		engine:       opts.Engine,
		log:          opts.Logger,
		maxConns:     maxConns,
		semaphore:    make(chan struct{}, maxConns),
		tlsConfig:    opts.TLSConfig,
		authEnabled:  opts.AuthEnabled,
		slowQueryMS:  slowMS,
		traceEnabled: opts.TraceEnabled,
		opBurst:      opts.OpBurst,
		opRate:       opts.OpRate,
		cursors:      newCursorManager(),
		txns:         newTxnManager(),
		prof:         newProfiler(),
		users:        newUserStore(opts.Engine),
		sessions:     auth.NewSessionManager(auth.DefaultSessionTTL),
		authConv:     newAuthConvManager(),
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
	// 保存监听器（受 s.mu 保护，避免与 Addr()/Close() 并发读写产生竞态）。
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()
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
	s.mu.Lock()
	ln := s.listener
	s.mu.Unlock()
	if ln == nil {
		return nil
	}
	return ln.Addr()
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

	// per-connection 限流：构造一个独立的令牌桶（来自 server 配置），使得
	// 单个连接突发过载不会影响其他连接；桶空时返回限流错误而非关闭连接。
	var connLimiter *ratelimit.Limiter
	if s.opBurst > 0 && s.opRate > 0 {
		connLimiter = ratelimit.NewLimiter(s.opBurst, s.opRate)
	}

	for {
		msg, err := wire.ReadMessage(conn)
		if err != nil {
			if !errors.Is(err, io.EOF) && !s.isClosed() {
				s.log.Debug("读取消息结束", "err", err)
			}
			return
		}

		// 限流：桶空则返回 MongoDB 错误并继续循环（不关闭连接），由客户端决定是否重试。
		if connLimiter != nil && !connLimiter.Take() {
			s.log.Warn("连接被限流", "remote", conn.RemoteAddr())
			_ = s.writeRateLimitResponse(conn, msg.Header.RequestID)
			continue
		}

		if err := s.handleMessage(conn, cc, msg); err != nil {
			s.log.Debug("处理消息失败", "err", err)
			return
		}
	}
}

// writeRateLimitResponse 向对端回写一条速率受限错误响应（保持连接，不丢弃）。
func (s *Server) writeRateLimitResponse(conn net.Conn, requestID int32) error {
	resp := bson.D{
		{Key: "ok", Value: 0.0},
		{Key: "code", Value: int32(50)}, // ExceededTimeLimit，与 MongoDB 行为近似
		{Key: "errmsg", Value: "rate limit exceeded"},
	}
	body, err := wire.EncodeOpMsg(requestID, resp)
	if err != nil {
		return err
	}
	_, err = conn.Write(body)
	return err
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
	ln := s.listener
	s.mu.Unlock()

	if ln != nil {
		ln.Close()
	}
	s.wg.Wait()
	return nil
}
