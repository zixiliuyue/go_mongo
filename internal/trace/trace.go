// Package trace 提供零外部依赖的轻量分布式追踪能力。
//
// 背景与动机：
//
//	项目已有聚合指标（P50/P99）与慢查询日志，但缺少“单次请求内跨层耗时归因”的手段——
//	无法回答“这条命令的耗时到底花在 dispatch、引擎匹配还是存储扫描？”。本包用内建实现
//	表达 OpenTelemetry 的核心概念（Trace / Span / Context 传播），但不引入任何第三方
//	SDK，符合项目“零外部依赖”的一贯取舍。
//
// 核心概念：
//
//   - Trace：一次请求的全过程，由唯一 TraceID 标识；
//   - Span：请求内一个可计时的工作单元（如 "dispatch"、"engine.find"、"storage.scan"），
//     含名称、起止时间、耗时、属性（key/value）与父子关系；
//   - Context：在调用链中传播“当前 Span”，子 Span 通过它挂到父 Span 之下。
//
// 用法：
//
//	ctx, span := trace.StartSpan(ctx, "dispatch")
//	defer span.End()
//	span.SetAttr("command", "find")
//	// 下游用 ctx 继续 StartSpan，即形成父子 span 树
package trace

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// idCounter 为无外部依赖的单调递增 ID 源（用于生成 TraceID/SpanID）。
var idCounter uint64

// nextID 返回下一个唯一 ID（并发安全）。
func nextID() uint64 { return atomic.AddUint64(&idCounter, 1) }

// Span 表示一个可计时的工作单元，并发安全。
type Span struct {
	traceID  uint64
	spanID   uint64
	parentID uint64 // 0 表示根 span
	name     string

	start time.Time
	end   time.Time // 零值表示尚未结束

	mu       sync.Mutex
	attrs    map[string]any
	children []*Span // 子 span（用于导出 span 树）
	ended    bool
}

// TraceID 返回所属 trace 的 ID。
func (s *Span) TraceID() uint64 { return s.traceID }

// SpanID 返回本 span 的 ID。
func (s *Span) SpanID() uint64 { return s.spanID }

// ParentID 返回父 span 的 ID（根 span 为 0）。
func (s *Span) ParentID() uint64 { return s.parentID }

// Name 返回 span 名称。
func (s *Span) Name() string { return s.name }

// SetAttr 为 span 附加一个属性（如 "command"→"find"、"ns"→"db.coll"）。
// span 结束后调用无效果（忽略），避免记录到已上报的数据。
func (s *Span) SetAttr(key string, value any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if s.attrs == nil {
		s.attrs = make(map[string]any)
	}
	s.attrs[key] = value
}

// Attrs 返回属性的浅拷贝（只读快照）。
func (s *Span) Attrs() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]any, len(s.attrs))
	for k, v := range s.attrs {
		out[k] = v
	}
	return out
}

// End 结束 span，记录结束时间。重复调用是幂等的（只记录首次）。
func (s *Span) End() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.end = time.Now()
	s.ended = true
}

// Duration 返回 span 耗时；若未结束，返回自开始到当前的耗时。
func (s *Span) Duration() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return s.end.Sub(s.start)
	}
	return time.Since(s.start)
}

// Children 返回子 span 的浅拷贝（只读快照），用于导出 span 树。
func (s *Span) Children() []*Span {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Span, len(s.children))
	copy(out, s.children)
	return out
}

// addChild 挂载一个子 span（并发安全）。
func (s *Span) addChild(child *Span) {
	s.mu.Lock()
	s.children = append(s.children, child)
	s.mu.Unlock()
}

// spanKey 是 context 中存放当前 span 的私有 key 类型（避免冲突）。
type spanKey struct{}

// StartSpan 在 ctx 基础上开启一个新 span 并返回携带该 span 的新 ctx。
//
//   - 若 ctx 中已有活跃 span，则新 span 作为其子 span（同一 trace，parentID 指向它）；
//   - 否则新建一个 trace 的根 span。
//
// 返回的 ctx 应向下游传播；调用方需在完成时调用 span.End()。ctx 为 nil 时按空背景处理。
func StartSpan(ctx context.Context, name string) (context.Context, *Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	child := &Span{
		spanID: nextID(),
		name:   name,
		start:  time.Now(),
	}
	if parent := SpanFromContext(ctx); parent != nil {
		child.traceID = parent.traceID
		child.parentID = parent.spanID
		parent.addChild(child)
	} else {
		child.traceID = nextID()
		child.parentID = 0
	}
	return context.WithValue(ctx, spanKey{}, child), child
}

// SpanFromContext 返回 ctx 中的当前活跃 span；不存在时返回 nil。
func SpanFromContext(ctx context.Context) *Span {
	if ctx == nil {
		return nil
	}
	if s, ok := ctx.Value(spanKey{}).(*Span); ok {
		return s
	}
	return nil
}
