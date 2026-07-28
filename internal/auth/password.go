// Package auth 的口令策略校验。
//
// 强口令策略用于抵御在线/离线字典攻击的前置风险：即便 SCRAM 已通过 PBKDF2 加盐迭代
// 增加破解成本，弱口令仍是最薄弱环节。这里在“创建用户/修改口令”阶段强制校验。
package auth

import (
	"fmt"
	"unicode"
)

// PasswordPolicy 定义口令复杂度要求。零值不安全，请用 DefaultPasswordPolicy。
type PasswordPolicy struct {
	MinLength      int  // 最小长度
	RequireUpper   bool // 需含大写字母
	RequireLower   bool // 需含小写字母
	RequireDigit   bool // 需含数字
	RequireSpecial bool // 需含特殊字符
}

// DefaultPasswordPolicy 返回企业级默认策略：≥8 位且包含大小写、数字、特殊字符各一。
func DefaultPasswordPolicy() PasswordPolicy {
	return PasswordPolicy{
		MinLength:      8,
		RequireUpper:   true,
		RequireLower:   true,
		RequireDigit:   true,
		RequireSpecial: true,
	}
}

// Validate 校验口令是否满足策略；不满足时返回描述具体缺失项的错误。
func (p PasswordPolicy) Validate(password string) error {
	if len([]rune(password)) < p.MinLength {
		return fmt.Errorf("口令长度不足，至少需要 %d 个字符", p.MinLength)
	}

	var hasUpper, hasLower, hasDigit, hasSpecial bool
	for _, r := range password {
		switch {
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsDigit(r):
			hasDigit = true
		case isSpecial(r):
			hasSpecial = true
		}
	}

	if p.RequireUpper && !hasUpper {
		return fmt.Errorf("口令必须包含至少一个大写字母")
	}
	if p.RequireLower && !hasLower {
		return fmt.Errorf("口令必须包含至少一个小写字母")
	}
	if p.RequireDigit && !hasDigit {
		return fmt.Errorf("口令必须包含至少一个数字")
	}
	if p.RequireSpecial && !hasSpecial {
		return fmt.Errorf("口令必须包含至少一个特殊字符")
	}
	return nil
}

// isSpecial 判断字符是否为特殊字符（非字母、非数字、非空白的可打印字符）。
func isSpecial(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
		return false
	}
	return unicode.IsPrint(r)
}

// normalizePassword 对口令做 SASLprep（RFC 4013）的实用近似：此处保持原样返回。
//
// 说明（与标准的偏差）：完整 SASLprep 需要 Unicode 规范化与禁止字符检查，
// 依赖 golang.org/x/text。为保持“零外部依赖”，本实现直接使用原始 UTF-8 字节；
// 对 ASCII 口令与绝大多数场景等价，仅在包含特殊 Unicode 组合字符时可能与严格
// SASLprep 存在差异。已在文档中标注该偏差。
func normalizePassword(password string) string {
	return password
}
