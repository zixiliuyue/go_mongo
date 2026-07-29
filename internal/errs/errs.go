// Package errs 定义了整个数据库系统统一的错误类型与错误码。
//
// 设计目标：
//   - 为不同层（存储层、查询层、协议层）提供一致的错误处理机制；
//   - 携带 MongoDB 兼容的错误码，便于线路协议层返回给客户端；
//   - 支持错误包装（wrapping），保留底层错误链，便于排查问题。
package errs

import (
	"errors"
	"fmt"
)

// Code 表示错误码。为兼容 MongoDB 客户端，部分错误码与 MongoDB 官方保持一致。
type Code int32

// 常用错误码定义。数值参考 MongoDB 官方错误码，以便客户端识别。
const (
	// CodeOK 表示无错误。
	CodeOK Code = 0
	// CodeInternalError 表示服务器内部错误。
	CodeInternalError Code = 1
	// CodeBadValue 表示传入的参数值非法。
	CodeBadValue Code = 2
	// CodeNamespaceNotFound 表示集合或数据库不存在。
	CodeNamespaceNotFound Code = 26
	// CodeDuplicateKey 表示唯一键冲突。
	CodeDuplicateKey Code = 11000
	// CodeCommandNotFound 表示不支持的命令。
	CodeCommandNotFound Code = 59
	// CodeFailedToParse 表示查询或命令解析失败。
	CodeFailedToParse Code = 9
	// CodeTypeMismatch 表示类型不匹配。
	CodeTypeMismatch Code = 14
	// CodeCursorNotFound 表示游标不存在或已耗尽。
	CodeCursorNotFound Code = 43
	// CodeAuthenticationFailed 表示认证失败（口令错误、协议违规等）。
	CodeAuthenticationFailed Code = 18
	// CodeUserNotFound 表示用户不存在。
	CodeUserNotFound Code = 11
	// CodeUserAlreadyExists 表示用户已存在。
	CodeUserAlreadyExists Code = 51003
	// CodeUnauthorized 表示未授权（未认证或权限不足）。
	CodeUnauthorized Code = 13
	// CodeWriteConflict 表示多文档事务提交时发生写写冲突（读/写的文档已被并发写改动）。
	// 数值与 MongoDB 官方 WriteConflict 一致，客户端可据此重试事务。
	CodeWriteConflict Code = 112
	// CodeNotWritablePrimary 表示当前节点非主节点（从节点只读），写操作应发往主节点。
	// 数值与 MongoDB 官方 NotWritablePrimary 一致。
	CodeNotWritablePrimary Code = 10107
)

// Error 是系统统一的错误类型，携带错误码、消息与被包装的底层错误。
type Error struct {
	Code    Code   // 错误码，用于程序判断与协议返回
	Message string // 人类可读的错误描述
	cause   error  // 被包装的底层错误，可为 nil
}

// Error 实现 error 接口，返回可读的错误字符串。
func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("[%d] %s: %v", e.Code, e.Message, e.cause)
	}
	return fmt.Sprintf("[%d] %s", e.Code, e.Message)
}

// Unwrap 返回底层错误，支持 errors.Is / errors.As 的错误链遍历。
func (e *Error) Unwrap() error {
	return e.cause
}

// New 创建一个不包装底层错误的新错误。
func New(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Newf 使用格式化字符串创建新错误。
func Newf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap 在保留底层错误链的同时，附加错误码与说明信息。
// 若 cause 为 nil，则返回 nil，便于在调用处直接透传。
func Wrap(cause error, code Code, message string) *Error {
	if cause == nil {
		return nil
	}
	return &Error{Code: code, Message: message, cause: cause}
}

// CodeOf 提取任意错误中的错误码。
// 若错误不是本包的 *Error 类型，则统一归类为内部错误。
func CodeOf(err error) Code {
	if err == nil {
		return CodeOK
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeInternalError
}
