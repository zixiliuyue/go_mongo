// Package auth 的基准测试：衡量 SCRAM 关键路径的性能。
//
// PBKDF2 迭代是 SCRAM 的主要成本来源，也是抵御离线爆破的安全参数。
// 基准帮助在“安全强度（迭代次数）”与“认证延迟”之间做权衡。
package auth

import "testing"

// BenchmarkSaltedPassword 衡量默认迭代次数下的 PBKDF2 派生开销。
func BenchmarkSaltedPassword(b *testing.B) {
	salt, _ := GenerateSalt(SaltLen)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := SaltedPassword("BenchPass1!", salt, DefaultIterationCount); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkNewCredential 衡量创建用户时的凭据生成开销（含盐生成 + PBKDF2）。
func BenchmarkNewCredential(b *testing.B) {
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := NewCredential("BenchPass1!", DefaultIterationCount); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFullHandshake 衡量一次完整的服务端 SCRAM 认证（Step1+Step2）开销。
func BenchmarkFullHandshake(b *testing.B) {
	cred, _ := NewCredential("BenchPass1!", DefaultIterationCount)
	lookup := func(string) (*Credential, bool) { return cred, true }
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		client := NewClient("u", "BenchPass1!")
		conv := NewConversation(lookup)
		cFirst, _ := client.FirstMessage()
		sFirst, _ := conv.Step1(cFirst)
		cFinal, _ := client.FinalMessage(sFirst)
		if _, err := conv.Step2(cFinal); err != nil {
			b.Fatal(err)
		}
	}
}
