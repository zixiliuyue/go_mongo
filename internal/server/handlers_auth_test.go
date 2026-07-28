// Package server 的认证与用户管理命令集成测试。
//
// 覆盖内容：
//   - createUser：成功、弱口令拒绝、重复用户、缺参
//   - 完整 saslStart/saslContinue SCRAM 握手（成功建立会话 + 互认）
//   - 认证失败：错误口令、禁用账户、未知用户、无效 conversationId、错误机制
//   - updateUser：改密后旧密失效/新密可用、启用禁用、非法状态
//   - dropUser 与 usersInfo
package server

import (
	"encoding/base64"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/auth"
)

// createUserCmd 通过命令创建用户，返回响应。
func createUserCmd(s *Server, db, user, pwd string) bson.D {
	return s.DispatchCommand(bson.D{
		{Key: "createUser", Value: user},
		{Key: "$db", Value: db},
		{Key: "pwd", Value: pwd},
		{Key: "roles", Value: bson.A{"readWrite"}},
	})
}

// doScramAuth 用给定口令对 db 下的 user 执行完整 SCRAM 握手，返回最终响应与客户端。
func doScramAuth(t *testing.T, s *Server, db, user, pwd string) (bson.D, *auth.Client) {
	t.Helper()
	client := auth.NewClient(user, pwd)
	cFirst, err := client.FirstMessage()
	if err != nil {
		t.Fatalf("client first 失败: %v", err)
	}
	startResp := s.DispatchCommand(bson.D{
		{Key: "saslStart", Value: 1},
		{Key: "$db", Value: db},
		{Key: "mechanism", Value: auth.MechanismName},
		{Key: "payload", Value: base64.StdEncoding.EncodeToString([]byte(cFirst))},
	})
	if respValue(startResp, "ok") != 1.0 {
		return startResp, client
	}
	convID := respValue(startResp, "conversationId")
	serverFirst := payloadString(respValue(startResp, "payload"))

	cFinal, err := client.FinalMessage(serverFirst)
	if err != nil {
		t.Fatalf("client final 失败: %v", err)
	}
	contResp := s.DispatchCommand(bson.D{
		{Key: "saslContinue", Value: 1},
		{Key: "$db", Value: db},
		{Key: "conversationId", Value: convID},
		{Key: "payload", Value: base64.StdEncoding.EncodeToString([]byte(cFinal))},
	})
	return contResp, client
}

// payloadString 将响应 payload（[]byte）转为字符串。
func payloadString(v any) string {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return ""
}

// TestCreateUserAndAuthenticate 验证创建用户后可完成完整 SCRAM 认证与互认。
func TestCreateUserAndAuthenticate(t *testing.T) {
	s := newTestServer(t)
	if respValue(createUserCmd(s, "app", "alice", "Str0ng!pw"), "ok") != 1.0 {
		t.Fatal("创建用户应成功")
	}

	resp, client := doScramAuth(t, s, "app", "alice", "Str0ng!pw")
	if respValue(resp, "ok") != 1.0 {
		t.Fatalf("认证应成功: %+v", resp)
	}
	if respValue(resp, "done") != true {
		t.Error("认证应标记 done=true")
	}
	// 会话令牌非空。
	if token, _ := respValue(resp, "sessionToken").(string); token == "" {
		t.Error("应签发会话令牌")
	}
	// 互认：客户端校验服务端签名。
	if err := client.ValidateServerFinal(payloadString(respValue(resp, "payload"))); err != nil {
		t.Errorf("服务端签名互认失败: %v", err)
	}
}

// TestCreateUserWeakPassword 验证弱口令被拒绝。
func TestCreateUserWeakPassword(t *testing.T) {
	s := newTestServer(t)
	if respValue(createUserCmd(s, "app", "weak", "abc"), "ok") != 0.0 {
		t.Error("弱口令应被拒绝")
	}
}

// TestCreateUserDuplicate 验证重复创建同名用户报错。
func TestCreateUserDuplicate(t *testing.T) {
	s := newTestServer(t)
	createUserCmd(s, "app", "dup", "Str0ng!pw")
	if respValue(createUserCmd(s, "app", "dup", "Str0ng!pw"), "ok") != 0.0 {
		t.Error("重复用户应报错")
	}
}

// TestCreateUserMissingArgs 验证缺参报错。
func TestCreateUserMissingArgs(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{{Key: "createUser", Value: ""}, {Key: "$db", Value: "app"}})
	if respValue(r, "ok") != 0.0 {
		t.Error("缺用户名应报错")
	}
}

// TestAuthWrongPassword 验证错误口令认证失败。
func TestAuthWrongPassword(t *testing.T) {
	s := newTestServer(t)
	createUserCmd(s, "app", "bob", "Correct1!")
	resp, _ := doScramAuth(t, s, "app", "bob", "Wrong123!")
	if respValue(resp, "ok") != 0.0 {
		t.Errorf("错误口令应认证失败: %+v", resp)
	}
}

// TestAuthUnknownUser 验证未知用户认证失败（走完流程后统一失败）。
func TestAuthUnknownUser(t *testing.T) {
	s := newTestServer(t)
	resp, _ := doScramAuth(t, s, "app", "ghost", "Whatever1!")
	if respValue(resp, "ok") != 0.0 {
		t.Errorf("未知用户应认证失败: %+v", resp)
	}
}

// TestAuthDisabledAccount 验证禁用账户无法认证。
func TestAuthDisabledAccount(t *testing.T) {
	s := newTestServer(t)
	createUserCmd(s, "app", "carol", "Str0ng!pw")
	// 禁用账户。
	r := s.DispatchCommand(bson.D{
		{Key: "updateUser", Value: "carol"},
		{Key: "$db", Value: "app"},
		{Key: "status", Value: "disabled"},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("禁用账户应成功: %+v", r)
	}
	resp, _ := doScramAuth(t, s, "app", "carol", "Str0ng!pw")
	if respValue(resp, "ok") != 0.0 {
		t.Error("禁用账户应无法认证")
	}
}

// TestAuthBadMechanismAndConvID 验证错误机制与无效 conversationId。
func TestAuthBadMechanismAndConvID(t *testing.T) {
	s := newTestServer(t)
	// 错误机制。
	r := s.DispatchCommand(bson.D{
		{Key: "saslStart", Value: 1},
		{Key: "$db", Value: "app"},
		{Key: "mechanism", Value: "SCRAM-SHA-1"},
		{Key: "payload", Value: base64.StdEncoding.EncodeToString([]byte("n,,n=u,r=abc"))},
	})
	if respValue(r, "ok") != 0.0 {
		t.Error("不支持的机制应报错")
	}
	// 无效 conversationId。
	r2 := s.DispatchCommand(bson.D{
		{Key: "saslContinue", Value: 1},
		{Key: "$db", Value: "app"},
		{Key: "conversationId", Value: int32(99999)},
		{Key: "payload", Value: base64.StdEncoding.EncodeToString([]byte("c=biws,r=x,p=AAAA"))},
	})
	if respValue(r2, "ok") != 0.0 {
		t.Error("无效 conversationId 应报错")
	}
}

// TestSaslStartBadPayload 验证非法 payload 报错。
func TestSaslStartBadPayload(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "saslStart", Value: 1},
		{Key: "$db", Value: "app"},
		{Key: "mechanism", Value: auth.MechanismName},
		{Key: "payload", Value: "!!not-base64!!"},
	})
	if respValue(r, "ok") != 0.0 {
		t.Error("非法 payload 应报错")
	}
}

// TestUpdateUserPassword 验证改密后旧密失效、新密可用。
func TestUpdateUserPassword(t *testing.T) {
	s := newTestServer(t)
	createUserCmd(s, "app", "dave", "OldPass1!")

	r := s.DispatchCommand(bson.D{
		{Key: "updateUser", Value: "dave"},
		{Key: "$db", Value: "app"},
		{Key: "pwd", Value: "NewPass2!"},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("改密应成功: %+v", r)
	}
	// 旧密失效。
	if old, _ := doScramAuth(t, s, "app", "dave", "OldPass1!"); respValue(old, "ok") != 0.0 {
		t.Error("旧口令应失效")
	}
	// 新密可用。
	if neu, _ := doScramAuth(t, s, "app", "dave", "NewPass2!"); respValue(neu, "ok") != 1.0 {
		t.Error("新口令应可用")
	}
}

// TestUpdateUserErrors 验证 updateUser 的错误分支。
func TestUpdateUserErrors(t *testing.T) {
	s := newTestServer(t)
	// 缺用户名。
	if respValue(s.DispatchCommand(bson.D{{Key: "updateUser", Value: ""}, {Key: "$db", Value: "app"}}), "ok") != 0.0 {
		t.Error("缺用户名应报错")
	}
	// 弱口令。
	createUserCmd(s, "app", "e", "Str0ng!pw")
	if respValue(s.DispatchCommand(bson.D{
		{Key: "updateUser", Value: "e"}, {Key: "$db", Value: "app"}, {Key: "pwd", Value: "weak"},
	}), "ok") != 0.0 {
		t.Error("弱口令应被拒绝")
	}
	// 非法状态。
	if respValue(s.DispatchCommand(bson.D{
		{Key: "updateUser", Value: "e"}, {Key: "$db", Value: "app"}, {Key: "status", Value: "frozen"},
	}), "ok") != 0.0 {
		t.Error("非法状态应报错")
	}
	// 改不存在用户的密码。
	if respValue(s.DispatchCommand(bson.D{
		{Key: "updateUser", Value: "nobody"}, {Key: "$db", Value: "app"}, {Key: "pwd", Value: "Str0ng!pw"},
	}), "ok") != 0.0 {
		t.Error("不存在用户改密应报错")
	}
}

// TestDropUserAndUsersInfo 验证删除用户与用户信息查询。
func TestDropUserAndUsersInfo(t *testing.T) {
	s := newTestServer(t)
	createUserCmd(s, "app", "frank", "Str0ng!pw")
	createUserCmd(s, "app", "grace", "Str0ng!pw")

	// usersInfo 指定用户。
	one := s.DispatchCommand(bson.D{{Key: "usersInfo", Value: "frank"}, {Key: "$db", Value: "app"}})
	users := respValue(one, "users").(bson.A)
	if len(users) != 1 {
		t.Fatalf("应返回 1 个用户: %+v", one)
	}
	u := users[0].(bson.D)
	// 响应不得包含 storedKey/serverKey。
	if respValue(u, "storedKey") != nil || respValue(u, "serverKey") != nil {
		t.Error("usersInfo 不应泄露密钥")
	}

	// usersInfo 全部。
	all := s.DispatchCommand(bson.D{{Key: "usersInfo", Value: int32(1)}, {Key: "$db", Value: "app"}})
	if len(respValue(all, "users").(bson.A)) != 2 {
		t.Errorf("应返回 2 个用户: %+v", all)
	}

	// dropUser。
	if respValue(s.DispatchCommand(bson.D{{Key: "dropUser", Value: "frank"}, {Key: "$db", Value: "app"}}), "ok") != 1.0 {
		t.Error("删除用户应成功")
	}
	// 删除后不可认证。
	if resp, _ := doScramAuth(t, s, "app", "frank", "Str0ng!pw"); respValue(resp, "ok") != 0.0 {
		t.Error("已删除用户应无法认证")
	}
	// 删除不存在用户报错。
	if respValue(s.DispatchCommand(bson.D{{Key: "dropUser", Value: "nobody"}, {Key: "$db", Value: "app"}}), "ok") != 0.0 {
		t.Error("删除不存在用户应报错")
	}
	// dropUser 缺用户名。
	if respValue(s.DispatchCommand(bson.D{{Key: "dropUser", Value: ""}, {Key: "$db", Value: "app"}}), "ok") != 0.0 {
		t.Error("缺用户名应报错")
	}
}

// TestCreateUserWithRoleDocs 验证 roles 支持 {role, db} 文档形式。
func TestCreateUserWithRoleDocs(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "createUser", Value: "roled"},
		{Key: "$db", Value: "app"},
		{Key: "pwd", Value: "Str0ng!pw"},
		{Key: "roles", Value: bson.A{
			bson.D{{Key: "role", Value: "readWrite"}, {Key: "db", Value: "app"}},
			"dbAdmin",
		}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Fatalf("创建带角色用户应成功: %+v", r)
	}
	info := s.DispatchCommand(bson.D{{Key: "usersInfo", Value: "roled"}, {Key: "$db", Value: "app"}})
	u := respValue(info, "users").(bson.A)[0].(bson.D)
	roles := respValue(u, "roles").(bson.A)
	if len(roles) != 2 {
		t.Errorf("应解析 2 个角色: %+v", roles)
	}
}
