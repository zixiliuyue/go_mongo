package logger

import "testing"

// TestNewLevels 验证不同级别与格式均能创建日志器并正常调用。
func TestNewLevels(t *testing.T) {
	for _, lvl := range []string{"debug", "info", "warn", "error", "unknown"} {
		l := New(lvl, "text")
		if l == nil {
			t.Fatalf("级别 %s 创建失败", lvl)
		}
		l.Debug("d")
		l.Info("i")
		l.Warn("w")
		l.Error("e")
	}
}

// TestJSONFormat 验证 JSON 格式与 With 子日志器。
func TestJSONFormat(t *testing.T) {
	l := New("info", "json").With("component", "test")
	l.Info("消息", "key", "value")
}
