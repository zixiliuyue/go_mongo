// Package auth 的 SCRAM-SHA-256 单元测试。
//
// 覆盖内容：
//   - RFC 7677 官方测试向量（验证 SaltedPassword/StoredKey/ServerKey/proof/signature）
//   - 完整客户端-服务端往返 + 互相认证
//   - 攻击场景：错误口令、nonce 篡改（重放）、用户不存在（抗枚举）、channel binding 篡改
//   - 消息解析边界与错误
//   - 迭代次数下限、盐长度、CSPRNG 随机性
package auth

import (
	"encoding/base64"
	"strings"
	"testing"
)

// TestRFC7677Vector 使用 RFC 7677 §5 的官方测试向量校验密码学原语。
//
// 向量参数：user="user", password="pencil", salt=base64("W22ZaJ0SNY7soEsUEjb6gQ=="),
// iterations=4096；期望的 ClientProof / ServerSignature 见 RFC 原文。
func TestRFC7677Vector(t *testing.T) {
	salt, _ := base64.StdEncoding.DecodeString("W22ZaJ0SNY7soEsUEjb6gQ==")
	salted, err := SaltedPassword("pencil", salt, 4096)
	if err != nil {
		t.Fatalf("SaltedPassword 失败: %v", err)
	}
	clientKey, storedKey, serverKey := DeriveKeys(salted)

	clientFirstBare := "n=user,r=rOprNGfwEbeRWgbNEkqO"
	serverFirst := "r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0," +
		"s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096"
	clientFinalWithoutProof := "c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"

	authMsg := authMessage(clientFirstBare, serverFirst, clientFinalWithoutProof)

	proof := computeClientProof(clientKey, storedKey, authMsg)
	gotProof := base64.StdEncoding.EncodeToString(proof)
	wantProof := "dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ="
	if gotProof != wantProof {
		t.Errorf("ClientProof 不匹配\n  got:  %s\n  want: %s", gotProof, wantProof)
	}

	sig := computeServerSignature(serverKey, authMsg)
	gotSig := base64.StdEncoding.EncodeToString(sig)
	wantSig := "6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4="
	if gotSig != wantSig {
		t.Errorf("ServerSignature 不匹配\n  got:  %s\n  want: %s", gotSig, wantSig)
	}

	// 反推 StoredKey 应与原始一致（服务端校验路径）。
	if !constantTimeEqual(recoverStoredKey(proof, storedKey, authMsg), storedKey) {
		t.Error("recoverStoredKey 未能还原 StoredKey")
	}
}

// testLookup 返回一个基于内存 map 的凭据查询函数。
func testLookup(t *testing.T, creds map[string]*Credential) func(string) (*Credential, bool) {
	t.Helper()
	return func(u string) (*Credential, bool) {
		c, ok := creds[u]
		return c, ok
	}
}

// TestFullRoundTripAndMutualAuth 验证完整四步握手与服务端签名互认。
func TestFullRoundTripAndMutualAuth(t *testing.T) {
	cred, err := NewCredential("S3cﾉret!pw", DefaultIterationCount)
	if err != nil {
		t.Fatalf("生成凭据失败: %v", err)
	}
	creds := map[string]*Credential{"alice": cred}

	client := NewClient("alice", "S3cﾉret!pw")
	conv := NewConversation(testLookup(t, creds))

	// client-first -> server-first
	cFirst, err := client.FirstMessage()
	if err != nil {
		t.Fatalf("client first 失败: %v", err)
	}
	sFirst, err := conv.Step1(cFirst)
	if err != nil {
		t.Fatalf("server step1 失败: %v", err)
	}
	// client-final -> server-final
	cFinal, err := client.FinalMessage(sFirst)
	if err != nil {
		t.Fatalf("client final 失败: %v", err)
	}
	sFinal, err := conv.Step2(cFinal)
	if err != nil {
		t.Fatalf("server step2 应认证成功: %v", err)
	}
	if !conv.Done() {
		t.Error("会话应处于完成态")
	}
	// 互认：客户端校验服务端签名。
	if err := client.ValidateServerFinal(sFinal); err != nil {
		t.Errorf("服务端签名互认失败: %v", err)
	}
	if conv.Username() != "alice" {
		t.Errorf("用户名应为 alice: %s", conv.Username())
	}
}

// TestWrongPassword 验证错误口令导致认证失败（proof 校验不通过）。
func TestWrongPassword(t *testing.T) {
	cred, _ := NewCredential("CorrectPw1!", DefaultIterationCount)
	creds := map[string]*Credential{"bob": cred}

	client := NewClient("bob", "WrongPw2!") // 错误口令
	conv := NewConversation(testLookup(t, creds))

	cFirst, _ := client.FirstMessage()
	sFirst, _ := conv.Step1(cFirst)
	cFinal, _ := client.FinalMessage(sFirst)
	if _, err := conv.Step2(cFinal); err == nil {
		t.Error("错误口令应认证失败")
	}
}

// TestUnknownUserAntiEnumeration 验证不存在的用户在 Step1 仍返回结构合法的 server-first，
// 失败推迟到 Step2 且返回统一的认证失败（抗用户名枚举）。
func TestUnknownUserAntiEnumeration(t *testing.T) {
	conv := NewConversation(testLookup(t, map[string]*Credential{}))
	client := NewClient("ghost", "whatever1!")

	cFirst, _ := client.FirstMessage()
	sFirst, err := conv.Step1(cFirst)
	if err != nil {
		t.Fatalf("未知用户的 Step1 不应报错（抗枚举）: %v", err)
	}
	// server-first 应包含合法的 salt 与迭代次数。
	if !strings.Contains(sFirst, "s=") || !strings.Contains(sFirst, "i=") {
		t.Errorf("server-first 结构应合法: %s", sFirst)
	}
	cFinal, _ := client.FinalMessage(sFirst)
	if _, err := conv.Step2(cFinal); err == nil {
		t.Error("未知用户应在 Step2 认证失败")
	}
}

// TestNonceTamperReplay 验证 client-final 中 nonce 被篡改时（重放/拼接）被拒绝。
func TestNonceTamperReplay(t *testing.T) {
	cred, _ := NewCredential("GoodPass9!", DefaultIterationCount)
	conv := NewConversation(testLookup(t, map[string]*Credential{"u": cred}))
	client := NewClient("u", "GoodPass9!")

	cFirst, _ := client.FirstMessage()
	sFirst, _ := conv.Step1(cFirst)
	cFinal, _ := client.FinalMessage(sFirst)

	// 篡改 client-final 的 nonce（把 r= 值改掉）。
	tampered := tamperAttr(cFinal, "r", "attacker-injected-nonce")
	if _, err := conv.Step2(tampered); err == nil {
		t.Error("nonce 被篡改应被拒绝")
	}
}

// TestChannelBindingTamper 验证 c= 被篡改（MITM 试图剥离 channel binding）时被拒绝。
func TestChannelBindingTamper(t *testing.T) {
	cred, _ := NewCredential("GoodPass9!", DefaultIterationCount)
	conv := NewConversation(testLookup(t, map[string]*Credential{"u": cred}))
	client := NewClient("u", "GoodPass9!")

	cFirst, _ := client.FirstMessage()
	sFirst, _ := conv.Step1(cFirst)
	cFinal, _ := client.FinalMessage(sFirst)

	tampered := tamperAttr(cFinal, "c", base64.StdEncoding.EncodeToString([]byte("y,,")))
	if _, err := conv.Step2(tampered); err == nil {
		t.Error("channel binding 被篡改应被拒绝")
	}
}

// TestServerNonceTamperDetectedByClient 验证服务端篡改 nonce 时客户端拒绝。
func TestServerNonceTamperDetectedByClient(t *testing.T) {
	client := NewClient("u", "pw")
	if _, err := client.FirstMessage(); err != nil {
		t.Fatal(err)
	}
	// 构造一个 nonce 前缀不匹配的伪 server-first。
	fake := "r=NOTthesamePrefix,s=" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")) + ",i=4096"
	if _, err := client.FinalMessage(fake); err == nil {
		t.Error("server nonce 前缀不匹配应被客户端拒绝")
	}
}

// TestStep2SignatureRejectsWrongServer 验证客户端会拒绝伪造的 server-final 签名。
func TestStep2SignatureRejectsWrongServer(t *testing.T) {
	cred, _ := NewCredential("GoodPass9!", DefaultIterationCount)
	conv := NewConversation(testLookup(t, map[string]*Credential{"u": cred}))
	client := NewClient("u", "GoodPass9!")

	cFirst, _ := client.FirstMessage()
	sFirst, _ := conv.Step1(cFirst)
	cFinal, _ := client.FinalMessage(sFirst)
	if _, err := conv.Step2(cFinal); err != nil {
		t.Fatal(err)
	}
	// 伪造 server-final。
	if err := client.ValidateServerFinal("v=" + base64.StdEncoding.EncodeToString([]byte("bogussignaturebytes!!"))); err == nil {
		t.Error("伪造的服务端签名应被拒绝")
	}
	// 服务端返回错误 e=。
	if err := client.ValidateServerFinal("e=other-error"); err == nil {
		t.Error("服务端错误响应应被识别")
	}
}

// TestStateMachineOrder 验证状态机拒绝乱序调用。
func TestStateMachineOrder(t *testing.T) {
	conv := NewConversation(testLookup(t, map[string]*Credential{}))
	// 未经 Step1 直接 Step2。
	if _, err := conv.Step2("c=biws,r=x,p=AAAA"); err == nil {
		t.Error("未经 Step1 的 Step2 应报错")
	}
	// Step1 两次：用全新会话，第一次成功，第二次因非初始态报错。
	conv2 := NewConversation(testLookup(t, map[string]*Credential{}))
	client := NewClient("u", "pw")
	cFirst, _ := client.FirstMessage()
	if _, err := conv2.Step1(cFirst); err != nil {
		t.Fatalf("首次 Step1 不应报错: %v", err)
	}
	if _, err := conv2.Step1(cFirst); err == nil {
		t.Error("重复 Step1 应报错")
	}
}

// TestParseClientFirstErrors 覆盖 client-first 解析的错误分支。
func TestParseClientFirstErrors(t *testing.T) {
	cases := []string{
		"z,,n=u,r=abc",  // 非法 GS2 flag
		"n,,r=abc",      // 缺用户名 n
		"n,,n=u",        // 缺 nonce r
		"n,",            // 缺 GS2 结尾逗号
		"p=,,n=u,r=abc", // channel binding 但后续在 conversation 层拒绝（这里仅解析）
	}
	for i, msg := range cases {
		if _, err := parseClientFirst(msg); err == nil && i < 4 {
			t.Errorf("用例 %d 期望解析报错: %q", i, msg)
		}
	}
}

// TestParseClientFinalErrors 覆盖 client-final 解析的错误分支。
func TestParseClientFinalErrors(t *testing.T) {
	cases := []string{
		"c=biws,r=abc",          // 缺 proof
		"r=abc,p=!!notbase64!!", // proof 非法 base64
		"c=biws,p=AAAA",         // 缺 nonce
	}
	for i, msg := range cases {
		if _, err := parseClientFinal(msg); err == nil {
			t.Errorf("用例 %d 期望解析报错: %q", i, msg)
		}
	}
}

// TestSaltedPasswordIterationFloor 验证迭代次数低于下限被拒绝。
func TestSaltedPasswordIterationFloor(t *testing.T) {
	if _, err := SaltedPassword("pw", []byte("0123456789abcdef"), 1000); err == nil {
		t.Error("低于 4096 的迭代次数应报错")
	}
}

// TestGenerateSaltLengthAndRandomness 验证盐长度下限与随机性。
func TestGenerateSaltLengthAndRandomness(t *testing.T) {
	s1, err := GenerateSalt(8) // 请求小于下限，应提升到 SaltLen
	if err != nil {
		t.Fatal(err)
	}
	if len(s1) != SaltLen {
		t.Errorf("盐长度应提升到 %d, 实际 %d", SaltLen, len(s1))
	}
	s2, _ := GenerateSalt(SaltLen)
	if constantTimeEqual(s1, s2) {
		t.Error("两次生成的盐不应相同（CSPRNG）")
	}
}

// TestSaslNameEscaping 验证用户名中的 ',' 与 '=' 转义与反转义往返一致。
func TestSaslNameEscaping(t *testing.T) {
	names := []string{"a,b", "a=b", "a=2Cb", "normal"}
	for _, n := range names {
		if got := decodeSaslName(encodeSaslName(n)); got != n {
			t.Errorf("转义往返不一致: %q -> %q", n, got)
		}
	}
}

// tamperAttr 将 SCRAM 消息中的某个属性 k= 的值替换为 newVal（用于攻击模拟）。
func tamperAttr(msg, key, newVal string) string {
	parts := strings.Split(msg, ",")
	for i, p := range parts {
		if strings.HasPrefix(p, key+"=") {
			parts[i] = key + "=" + newVal
		}
	}
	return strings.Join(parts, ",")
}
