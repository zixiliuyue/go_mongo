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
}

// New 根据级别与格式创建日志器。
//
//   - level:  debug/info/warn/error，非法值回退为 info；
//   - format: json 输出结构化 JSON，其余（如 text）输出可读文本。
func New(level, format string) *Logger {
	opts := &slog.HandlerOptions{Level: parseLevel(level)}

	var handler slog.Handler
	if strings.EqualFold(format, "json") {
		handler = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		handler = slog.NewTextHandler(os.Stdout, opts)
	}
	return &Logger{inner: slog.New(handler)}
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
