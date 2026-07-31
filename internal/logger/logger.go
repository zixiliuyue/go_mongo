// Package logger 提供轻量的结构化日志能力。
//
// 不引入第三方日志库，基于标准库 log/slog 封装，
// 以满足“性能监控 + 日志记录”的企业级要求，同时保持零外部依赖。
package logger

import (
	"context"
	"log/slog"
	"os"
	"strings"
)

// Logger 是对 slog.Logger 的薄封装，暴露常用的分级日志方法。
type Logger struct {
	inner *slog.Logger
	// levelVar 持有当前日志级别，支持运行时动态调整（如 SIGHUP 热加载）。
	// slog 的 Handler 通过引用它读取级别，故 SetLevel 后立即生效。
	levelVar *slog.LevelVar
}

// New 根据级别与格式创建日志器。
//
//   - level:  debug/info/warn/error，非法值回退为 info；
//   - format: json 输出结构化 JSON，其余（如 text）输出可读文本。
func New(level, format string) *Logger {
	lv := new(slog.LevelVar)
	lv.Set(parseLevel(level))
	opts := &slog.HandlerOptions{Level: lv}

	var handler slog.Handler
	if strings.EqualFold(format, "json") {
		handler = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		handler = slog.NewTextHandler(os.Stdout, opts)
	}
	return &Logger{inner: slog.New(handler), levelVar: lv}
}

// SetLevel 在运行时动态调整日志级别（用于 SIGHUP 配置热加载）。
// 非法级别回退为 info。调整立即对后续日志生效，无需重建日志器。
func (l *Logger) SetLevel(level string) {
	if l.levelVar != nil {
		l.levelVar.Set(parseLevel(level))
	}
}

// Level 返回当前日志级别的字符串表示（debug/info/warn/error）。
func (l *Logger) Level() string {
	if l.levelVar == nil {
		return "info"
	}
	switch l.levelVar.Level() {
	case slog.LevelDebug:
		return "debug"
	case slog.LevelWarn:
		return "warn"
	case slog.LevelError:
		return "error"
	default:
		return "info"
	}
}

// parseLevel 将字符串级别转换为 slog.Level，未知级别回退为 Info。
func parseLevel(level string) slog.Level {
	switch strings.ToLower(level) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Debug 记录调试级别日志。args 为交替的 key/value 键值对。
func (l *Logger) Debug(msg string, args ...any) { l.inner.Debug(msg, args...) }

// Info 记录信息级别日志。
func (l *Logger) Info(msg string, args ...any) { l.inner.Info(msg, args...) }

// Warn 记录警告级别日志。
func (l *Logger) Warn(msg string, args ...any) { l.inner.Warn(msg, args...) }

// Error 记录错误级别日志。
func (l *Logger) Error(msg string, args ...any) { l.inner.Error(msg, args...) }

// With 返回一个附带固定字段的子日志器，便于携带请求上下文。
func (l *Logger) With(args ...any) *Logger {
	return &Logger{inner: l.inner.With(args...)}
}

// LogAttrs 是给内部使用的上下文日志方法，避免在热点路径分配。
func (l *Logger) LogAttrs(ctx context.Context, level slog.Level, msg string, attrs ...slog.Attr) {
	l.inner.LogAttrs(ctx, level, msg, attrs...)
}
