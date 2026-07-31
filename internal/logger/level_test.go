// Package logger 的动态级别调整测试（SIGHUP 热加载支持）。
package logger

import "testing"

// TestSetLevelDynamic 验证运行时动态调整日志级别生效。
func TestSetLevelDynamic(t *testing.T) {
	l := New("info", "text")
	if l.Level() != "info" {
		t.Fatalf("初始级别应为 info，实际 %s", l.Level())
	}
	l.SetLevel("debug")
	if l.Level() != "debug" {
		t.Fatalf("调整后应为 debug，实际 %s", l.Level())
	}
	l.SetLevel("warn")
	if l.Level() != "warn" {
		t.Fatalf("调整后应为 warn，实际 %s", l.Level())
	}
	l.SetLevel("error")
	if l.Level() != "error" {
		t.Fatalf("调整后应为 error，实际 %s", l.Level())
	}
	// 非法级别回退 info。
	l.SetLevel("nonsense")
	if l.Level() != "info" {
		t.Fatalf("非法级别应回退 info，实际 %s", l.Level())
	}
}

// TestLevelNilVarSafe 验证未初始化 levelVar 时 Level() 安全返回默认值。
func TestLevelNilVarSafe(t *testing.T) {
	var l Logger // 零值，levelVar 为 nil
	if l.Level() != "info" {
		t.Fatalf("零值 Logger 的 Level() 应返回 info，实际 %s", l.Level())
	}
	l.SetLevel("debug") // 不应 panic
}
