// Package ratelimit 提供轻量令牌桶限流器。
//
// 背景与动机：
//
//	网络服务在过载时需要“优雅拒绝”——直接关闭连接会让客户端重试风暴，浪费双方资源。
//	令牌桶是最常见且实现简单的限流算法：桶以固定速率补充令牌，每来一个请求消耗一个，
//	桶空则拒绝（返回可识别的错误供调用方处理）。本包仅一个并发安全类型，无外部依赖。
//
// 算法：桶容量为 capacity，每 rateNs（纳秒）补充一个令牌，直至填满。
//   - 初始桶为满（capacity 个令牌），便于冷启动突发处理；
//   - Take(n) 试图消耗 n 个令牌：成功返回 true，桶空/不足返回 false。
//   - 不带锁的高频调用：内部用 mutex 保护 state（current/lastRefill）。
//
// 与学项目“调优可见性”目标配套：Limiter 也提供 snap（当前剩余令牌）以便观察/导出。
package ratelimit

import (
	"sync"
	"time"
)

// Limiter 是一个并发安全的令牌桶限流器。
type Limiter struct {
	mu sync.Mutex

	capacity   int           // 桶容量（最大令牌数）
	refillRate time.Duration // 补充一个令牌的间隔
	current    int           // 当前可用令牌数
	lastRefill time.Time     // 上次补充时间（用于累计应补充的令牌）
}

// NewLimiter 创建容量为 capacity、以 rate 速率补充令牌（每秒 rate 次）的限流器。
//   - capacity <= 0 或 rate <= 0 返回 nil（调用方应处理为“未启用限流”）。
func NewLimiter(capacity int, rate int) *Limiter {
	if capacity <= 0 || rate <= 0 {
		return nil
	}
	return &Limiter{
		capacity:   capacity,
		refillRate: time.Second / time.Duration(rate),
		current:    capacity,
		lastRefill: time.Now(),
	}
}

// Take 试图消耗一个令牌；返回 true 表示允许（扣减成功），false 表示被限流。
func (l *Limiter) Take() bool {
	if l == nil {
		return true // 未启用限流
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// 按流逝时间补充令牌（计算应补多少，向上取整为 1）。
	now := time.Now()
	elapsed := now.Sub(l.lastRefill)
	if elapsed >= l.refillRate {
		// 补充 floor(elapsed / refillRate) 个令牌，上限 capacity。
		added := int(elapsed / l.refillRate)
		l.current += added
		if l.current > l.capacity {
			l.current = l.capacity
		}
		l.lastRefill = l.lastRefill.Add(time.Duration(added) * l.refillRate)
	}
	if l.current <= 0 {
		return false
	}
	l.current--
	return true
}

// Snapshot 返回桶当前状态（capacity, available）。仅供观察/测试用。
func (l *Limiter) Snapshot() (capacity, available int) {
	if l == nil {
		return 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.capacity, l.current
}
