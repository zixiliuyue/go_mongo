// Package auth 的会话与令牌管理。
//
// 认证成功后建立一个会话（session），签发一个不可预测的会话令牌（token）。
// 令牌用于后续请求的身份标识，具备空闲/绝对过期策略，过期后需重新认证。
// 令牌本身由 CSPRNG 生成并以 base64 传输；服务端仅保存令牌到会话的映射。
package auth

import (
	"encoding/base64"
	"fmt"
	"sync"
	"time"

	"crypto/rand"
)

const (
	// tokenBytes 是会话令牌的随机字节数（编码前）。32 字节 = 256 位熵。
	tokenBytes = 32
	// DefaultSessionTTL 是会话的默认存活时长（自签发起）。
	DefaultSessionTTL = 30 * time.Minute
)

// Session 表示一次成功认证后建立的会话。
type Session struct {
	Token     string    // 会话令牌（base64）
	Username  string    // 认证通过的用户名
	CreatedAt time.Time // 建立时间
	ExpiresAt time.Time // 绝对过期时间
}

// Expired 报告会话在给定时刻是否已过期。
func (s *Session) Expired(now time.Time) bool {
	return now.After(s.ExpiresAt)
}

// SessionManager 管理活跃会话，并发安全。
type SessionManager struct {
	mu       sync.Mutex
	ttl      time.Duration
	sessions map[string]*Session // token -> session
	now      func() time.Time    // 时间源，便于测试注入
}

// NewSessionManager 创建会话管理器。ttl<=0 时使用 DefaultSessionTTL。
func NewSessionManager(ttl time.Duration) *SessionManager {
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	return &SessionManager{
		ttl:      ttl,
		sessions: make(map[string]*Session),
		now:      time.Now,
	}
}

// generateToken 生成一个 base64 编码的高熵随机令牌。
func generateToken() (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("生成会话令牌失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// Establish 为指定用户建立会话并返回令牌。
func (m *SessionManager) Establish(username string) (*Session, error) {
	token, err := generateToken()
	if err != nil {
		return nil, err
	}
	now := m.now()
	sess := &Session{
		Token:     token,
		Username:  username,
		CreatedAt: now,
		ExpiresAt: now.Add(m.ttl),
	}
	m.mu.Lock()
	m.sessions[token] = sess
	m.mu.Unlock()
	return sess, nil
}

// Validate 校验令牌并返回对应会话；令牌不存在或已过期时返回 (nil, false)。
// 过期会话会被顺带清理。
func (m *SessionManager) Validate(token string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[token]
	if !ok {
		return nil, false
	}
	if sess.Expired(m.now()) {
		delete(m.sessions, token)
		return nil, false
	}
	return sess, true
}

// Revoke 主动注销一个会话（如 logout），返回是否确有会话被移除。
func (m *SessionManager) Revoke(token string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sessions[token]; ok {
		delete(m.sessions, token)
		return true
	}
	return false
}

// ReapExpired 清理所有已过期会话，返回清理数量。供后台定期调用。
func (m *SessionManager) ReapExpired() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	n := 0
	for token, sess := range m.sessions {
		if sess.Expired(now) {
			delete(m.sessions, token)
			n++
		}
	}
	return n
}

// Count 返回当前活跃会话数量，供监控与测试使用。
func (m *SessionManager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}
