package errs

import (
	"errors"
	"testing"
)

// TestNewAndError 验证基本错误创建与格式化。
func TestNewAndError(t *testing.T) {
	e := New(CodeBadValue, "非法值")
	if e.Code != CodeBadValue {
		t.Errorf("错误码错误: %d", e.Code)
	}
	if e.Error() != "[2] 非法值" {
		t.Errorf("错误字符串错误: %s", e.Error())
	}
}

// TestNewf 验证格式化错误创建。
func TestNewf(t *testing.T) {
	e := Newf(CodeCommandNotFound, "不支持: %s", "foo")
	if e.Error() != "[59] 不支持: foo" {
		t.Errorf("格式化错误错误: %s", e.Error())
	}
}

// TestWrap 验证错误包装与解包。
func TestWrap(t *testing.T) {
	base := errors.New("底层错误")
	e := Wrap(base, CodeInternalError, "包装说明")
	if !errors.Is(e, base) {
		t.Error("期望 errors.Is 能匹配底层错误")
	}
	if e.Unwrap() != base {
		t.Error("Unwrap 应返回底层错误")
	}
	// Wrap nil 应返回 nil。
	if Wrap(nil, CodeInternalError, "x") != nil {
		t.Error("Wrap nil 应返回 nil")
	}
}

// TestCodeOf 验证错误码提取。
func TestCodeOf(t *testing.T) {
	if CodeOf(nil) != CodeOK {
		t.Error("nil 错误应返回 CodeOK")
	}
	if CodeOf(New(CodeDuplicateKey, "dup")) != CodeDuplicateKey {
		t.Error("应提取自定义错误码")
	}
	if CodeOf(errors.New("普通错误")) != CodeInternalError {
		t.Error("普通错误应归类为内部错误")
	}
}
