// Package auth 的口令策略、凭据与会话管理单元测试。
package auth

import (
	"testing"
	"time"
)

// TestPasswordPolicy 验证强口令策略的各项校验。
func TestPasswordPolicy(t *testing.T) {
	p := DefaultPasswordPolicy()
	cases := []struct {
		pw   string
		ok   bool
		desc string
	}{
		{"Aa1!aaaa", true, "满足全部要求"},
		{"Aa1!", false, "长度不足"},
		{"aa1!aaaa", false, "缺大写"},
		{"AA1!AAAA", false, "缺小写"},
		{"Aaaa!aaa", false, "缺数字"},
		{"Aa1aaaaa", false, "缺特殊字符"},
	}
	for _, tc := range cases {
		err := p.Validate(tc.pw)
		if tc.ok && err != nil {
			t.Errorf("%s: 期望通过, 实际 %v", tc.desc, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: 期望失败, 实际通过 (pw=%q)", tc.desc, tc.pw)
		}
	}
}

// TestCredentialGenerateAndValidate 验证凭据生成、字段与校验。
func TestCredentialGenerateAndValidate(t *testing.T) {
	cred, err := NewCredential("Str0ng!pw", DefaultIterationCount)
	if err != nil {
		t.Fatalf("生成凭据失败: %v", err)
	}
	if cred.Mechanism != MechanismName {
		t.Errorf("机制应为 %s", MechanismName)
	}
	if cred.Iterations < MinIterationCount {
		t.Errorf("迭代次数应 ≥ %d", MinIterationCount)
	}
	if err := cred.Validate(); err != nil {
		t.Errorf("合法凭据不应校验失败: %v", err)
	}
	// 不存储明文口令等价物：salt/storedKey/serverKey 均为非空 base64。
	if cred.Salt == "" || cred.StoredKey == "" || cred.ServerKey == "" {
		t.Error("凭据字段不应为空")
	}
}

// TestCredentialLowIterationBoost 验证迭代次数过低时被提升到默认值。
func TestCredentialLowIterationBoost(t *testing.T) {
	cred, err := NewCredential("Str0ng!pw", 100)
	if err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	if cred.Iterations != DefaultIterationCount {
		t.Errorf("过低迭代次数应提升到 %d, 实际 %d", DefaultIterationCount, cred.Iterations)
	}
}

// TestCredentialValidateErrors 覆盖非法凭据的校验分支。
func TestCredentialValidateErrors(t *testing.T) {
	cases := []Credential{
		{Mechanism: "OTHER", Iterations: 4096, Salt: "AAAA", StoredKey: "AAAA", ServerKey: "AAAA"},
		{Mechanism: MechanismName, Iterations: 100, Salt: "AAAA", StoredKey: "AAAA", ServerKey: "AAAA"},
		{Mechanism: MechanismName, Iterations: 4096, Salt: "!!bad", StoredKey: "AAAA", ServerKey: "AAAA"},
		{Mechanism: MechanismName, Iterations: 4096, Salt: "AAAA", StoredKey: "!!bad", ServerKey: "AAAA"},
		{Mechanism: MechanismName, Iterations: 4096, Salt: "AAAA", StoredKey: "AAAA", ServerKey: "!!bad"},
	}
	for i, c := range cases {
		if err := c.Validate(); err == nil {
			t.Errorf("用例 %d 期望校验失败", i)
		}
	}
}

// TestSessionEstablishValidateRevoke 验证会话建立、校验、注销流程。
func TestSessionEstablishValidateRevoke(t *testing.T) {
	m := NewSessionManager(time.Minute)
	sess, err := m.Establish("alice")
	if err != nil {
		t.Fatalf("建立会话失败: %v", err)
	}
	if sess.Token == "" || sess.Username != "alice" {
		t.Errorf("会话字段异常: %+v", sess)
	}
	got, ok := m.Validate(sess.Token)
	if !ok || got.Username != "alice" {
		t.Error("有效令牌应校验通过")
	}
	if !m.Revoke(sess.Token) {
		t.Error("注销应成功")
	}
	if _, ok := m.Validate(sess.Token); ok {
		t.Error("注销后令牌应失效")
	}
}

// TestSessionExpiry 验证会话过期与清理。
func TestSessionExpiry(t *testing.T) {
	m := NewSessionManager(time.Hour)
	// 注入可控时间源。
	base := time.Now()
	m.now = func() time.Time { return base }
	sess, _ := m.Establish("bob")

	// 快进到过期之后。
	m.now = func() time.Time { return base.Add(2 * time.Hour) }
	if _, ok := m.Validate(sess.Token); ok {
		t.Error("过期令牌应失效")
	}

	// 再建一个并验证清理计数。
	m.now = func() time.Time { return base }
	m.Establish("carol")
	m.now = func() time.Time { return base.Add(2 * time.Hour) }
	if reaped := m.ReapExpired(); reaped < 1 {
		t.Errorf("应至少清理 1 个过期会话, 实际 %d", reaped)
	}
}

// TestSessionTokenUniqueness 验证令牌高熵不重复。
func TestSessionTokenUniqueness(t *testing.T) {
	m := NewSessionManager(0) // 使用默认 TTL
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		s, _ := m.Establish("u")
		if seen[s.Token] {
			t.Fatal("令牌发生重复，熵不足")
		}
		seen[s.Token] = true
	}
	if m.Count() != 100 {
		t.Errorf("应有 100 个活跃会话, 实际 %d", m.Count())
	}
	// 校验不存在的令牌。
	if _, ok := m.Validate("nonexistent"); ok {
		t.Error("不存在的令牌不应校验通过")
	}
	if m.Revoke("nonexistent") {
		t.Error("注销不存在的令牌应返回 false")
	}
}
