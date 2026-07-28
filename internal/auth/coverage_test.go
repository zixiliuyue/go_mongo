// Package auth 的补充覆盖测试：针对错误分支与边界条件。
package auth

import (
	"encoding/base64"
	"strings"
	"testing"
)

// TestGS2FlagYAndChannelBinding 验证 GS2 flag "y" 的完整往返（客户端声明支持 CB 但不使用）。
func TestGS2FlagYAndChannelBinding(t *testing.T) {
	cred, _ := NewCredential("GoodPass9!", DefaultIterationCount)
	conv := NewConversation(testLookup(t, map[string]*Credential{"u": cred}))

	client := NewClient("u", "GoodPass9!")
	client.gs2Header = "y,," // 客户端支持 CB 但认为服务端不支持

	cFirst, _ := client.FirstMessage()
	sFirst, err := conv.Step1(cFirst)
	if err != nil {
		t.Fatalf("Step1 失败: %v", err)
	}
	cFinal, _ := client.FinalMessage(sFirst)
	sFinal, err := conv.Step2(cFinal)
	if err != nil {
		t.Fatalf("y flag 应认证成功: %v", err)
	}
	if err := client.ValidateServerFinal(sFinal); err != nil {
		t.Errorf("互认失败: %v", err)
	}
}

// TestChannelBindingRequestedRejected 验证客户端请求真实 CB（p=）时服务端拒绝。
func TestChannelBindingRequestedRejected(t *testing.T) {
	cred, _ := NewCredential("GoodPass9!", DefaultIterationCount)
	conv := NewConversation(testLookup(t, map[string]*Credential{"u": cred}))

	// 手工构造带 p= 的 client-first。
	cFirst := "p=tls-server-end-point,,n=u,r=clientnonce123"
	sFirst, err := conv.Step1(cFirst)
	if err != nil {
		t.Fatalf("Step1 解析应成功: %v", err)
	}
	// 取 combined-nonce 构造 client-final（c= 用 p= 头的 base64）。
	attrs, _ := parseAttributes(sFirst)
	cbind := base64.StdEncoding.EncodeToString([]byte("p=tls-server-end-point,,"))
	cFinal := "c=" + cbind + ",r=" + attrs["r"] + ",p=" + base64.StdEncoding.EncodeToString([]byte("dummyproofbytes!"))
	if _, err := conv.Step2(cFinal); err == nil {
		t.Error("请求真实 channel binding 应被拒绝")
	}
}

// TestParseIterationsErrors 覆盖迭代次数解析错误分支。
func TestParseIterationsErrors(t *testing.T) {
	if _, err := parseIterations("abc"); err == nil {
		t.Error("非数字迭代次数应报错")
	}
	if _, err := parseIterations("1000"); err == nil {
		t.Error("低于下限的迭代次数应报错")
	}
	if n, err := parseIterations("4096"); err != nil || n != 4096 {
		t.Errorf("合法迭代次数应通过: %d %v", n, err)
	}
}

// TestParseAttributesError 覆盖属性解析的非法片段分支。
func TestParseAttributesError(t *testing.T) {
	if _, err := parseAttributes("=noKey"); err == nil {
		t.Error("缺 key 的片段应报错")
	}
	// 空片段应被跳过而不报错。
	if _, err := parseAttributes("a=1,,b=2"); err != nil {
		t.Errorf("空片段应被跳过: %v", err)
	}
}

// TestSplitGS2FlagErrors 覆盖 GS2 flag 解析错误。
func TestSplitGS2FlagErrors(t *testing.T) {
	if _, _, err := splitGS2Flag("z,,rest"); err == nil {
		t.Error("非法 flag 应报错")
	}
	if _, _, err := splitGS2Flag("p=noComma"); err == nil {
		t.Error("p= 无逗号应报错")
	}
}

// TestFinalMessageBadServerFirst 覆盖客户端对非法 server-first 的处理。
func TestFinalMessageBadServerFirst(t *testing.T) {
	cases := []string{
		"s=AAAA,i=4096",                  // 缺 nonce r
		"r=x",                            // 缺 salt/iterations（nonce 前缀也不匹配）
		"r=CLIENTNONCE,s=!!bad!!,i=4096", // salt 非法 base64（且 nonce 前缀需匹配）
		"r=CLIENTNONCE,s=AAAA",           // 缺 i
		"r=CLIENTNONCE,s=AAAA,i=100",     // i 低于下限
		"r=CLIENTNONCE,s=AAAA,i=abc",     // i 非数字
	}
	for i, sf := range cases {
		client := NewClient("u", "pw")
		first, _ := client.FirstMessage()
		// 用真实 client nonce 前缀替换占位，确保只测目标错误分支。
		nonce := extractNonce(first)
		sf = strings.ReplaceAll(sf, "CLIENTNONCE", nonce)
		if _, err := client.FinalMessage(sf); err == nil {
			t.Errorf("用例 %d 期望报错: %q", i, sf)
		}
	}
}

// TestValidateServerFinalBadInputs 覆盖 server-final 校验的错误分支。
func TestValidateServerFinalBadInputs(t *testing.T) {
	client := NewClient("u", "pw")
	client.serverSignature = []byte("expected-signature")

	if err := client.ValidateServerFinal("=bad"); err == nil {
		t.Error("非法属性应报错")
	}
	if err := client.ValidateServerFinal("x=1"); err == nil {
		t.Error("缺 v 应报错")
	}
	if err := client.ValidateServerFinal("v=!!notbase64!!"); err == nil {
		t.Error("v 非法 base64 应报错")
	}
}

// TestParseClientFinalMissingC 覆盖 client-final 缺 channel-binding 的分支。
func TestParseClientFinalMissingC(t *testing.T) {
	if _, err := parseClientFinal("r=abc,p=AAAA"); err == nil {
		t.Error("缺 c 属性应报错")
	}
}

// TestPasswordPolicyUnicodeSpecial 覆盖 isSpecial 对不可打印/字母的判断。
func TestPasswordPolicyUnicodeSpecial(t *testing.T) {
	p := DefaultPasswordPolicy()
	// 含中文（视为字母，非特殊字符）——缺特殊字符应失败。
	if err := p.Validate("Aa1中文密码"); err == nil {
		t.Error("仅含中文而无特殊字符应失败")
	}
	// 含特殊字符 '@'。
	if err := p.Validate("Aa1@好的密码"); err != nil {
		t.Errorf("含特殊字符应通过: %v", err)
	}
}

// extractNonce 从 client-first 消息中提取 r= 的值。
func extractNonce(clientFirst string) string {
	idx := strings.Index(clientFirst, "r=")
	if idx < 0 {
		return ""
	}
	return clientFirst[idx+2:]
}
