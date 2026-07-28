// Package server 的命令级鉴权（RBAC）测试。
//
// 覆盖：
//   - 鉴权关闭（默认）时所有命令放行；
//   - 鉴权开启后未认证连接被拒（Unauthorized）；
//   - Bootstrap 例外：空用户库允许创建首个用户；
//   - read 角色可读不可写；readWrite 可读可写；
//   - useradmin 可管理用户但不可读写数据；
//   - 完整 SCRAM 认证后连接被授予对应角色权限；
//   - roleGrants 的角色→权限映射。
package server

import (
	"encoding/base64"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/auth"
	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
)

// newAuthTestServer 创建一个开启命令级鉴权的测试服务器。
func newAuthTestServer(t *testing.T) *Server {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	eng := engine.New(store, nil)
	return New(Options{Engine: eng, Logger: logger.New("error", "text"), AuthEnabled: true})
}

// dispatchAs 以给定连接上下文分发命令，用于模拟已认证/未认证连接。
func (s *Server) dispatchAs(cc *connContext, cmd bson.D) bson.D {
	return s.dispatch(cc, cmd)
}

// authedConn 在 userStore 中创建带指定角色的用户，并返回一个已认证的连接上下文。
// 由于角色在鉴权时从 userStore 动态读取，这里必须真正落库用户记录。
func authedConn(t *testing.T, s *Server, user, db string, roles ...string) *connContext {
	t.Helper()
	cred, err := auth.NewCredential("Str0ng!pw", 4096)
	if err != nil {
		t.Fatalf("生成凭据失败: %v", err)
	}
	if err := s.users.CreateUser(db, user, cred, roles); err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	return &connContext{authed: true, username: user, authDB: db}
}

// TestAuthDisabledAllowsAll 验证鉴权关闭时（默认）所有命令放行。
func TestAuthDisabledAllowsAll(t *testing.T) {
	s := newTestServer(t) // 默认 AuthEnabled=false
	r := s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}},
	})
	if respValue(r, "ok") != 1.0 {
		t.Errorf("鉴权关闭时 insert 应成功: %+v", r)
	}
}

// TestAuthRejectsUnauthenticated 验证鉴权开启后未认证连接被拒。
func TestAuthRejectsUnauthenticated(t *testing.T) {
	s := newAuthTestServer(t)
	r := s.dispatchAs(&connContext{}, bson.D{
		{Key: "find", Value: "c"}, {Key: "$db", Value: "t"},
	})
	if respValue(r, "ok") != 0.0 {
		t.Fatalf("未认证连接应被拒: %+v", r)
	}
	if code, _ := respValue(r, "code").(int32); code != int32(errs.CodeUnauthorized) {
		t.Errorf("期望 Unauthorized(13)，实际 %d", code)
	}
}

// TestAuthBootstrapCreateFirstUser 验证空用户库允许无认证创建首个用户，
// 但库中已有用户后未认证创建将被拒。
func TestAuthBootstrapCreateFirstUser(t *testing.T) {
	s := newAuthTestServer(t)
	// 首个用户：允许。
	if respValue(createUserCmd(s, "app", "admin", "Str0ng!pw"), "ok") != 1.0 {
		t.Fatal("空用户库应允许创建首个用户")
	}
	// 已有用户后，未认证再建用户应被拒。
	r := createUserCmd(s, "app", "second", "Str0ng!pw")
	if respValue(r, "ok") != 0.0 {
		t.Errorf("已有用户后未认证创建应被拒: %+v", r)
	}
}

// TestAuthReadRoleCannotWrite 验证 read 角色可读不可写。
func TestAuthReadRoleCannotWrite(t *testing.T) {
	s := newAuthTestServer(t)
	reader := authedConn(t, s, "reader", "t", "read")

	// 读放行。
	if respValue(s.dispatchAs(reader, bson.D{{Key: "find", Value: "c"}, {Key: "$db", Value: "t"}}), "ok") != 1.0 {
		t.Error("read 角色应可执行 find")
	}
	// 写被拒。
	w := s.dispatchAs(reader, bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}},
	})
	if respValue(w, "ok") != 0.0 {
		t.Errorf("read 角色不应可写: %+v", w)
	}
}

// TestAuthReadWriteRole 验证 readWrite 角色可读可写。
func TestAuthReadWriteRole(t *testing.T) {
	s := newAuthTestServer(t)
	rw := authedConn(t, s, "rw", "t", "readWrite")
	w := s.dispatchAs(rw, bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "t"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}},
	})
	if respValue(w, "ok") != 1.0 {
		t.Errorf("readWrite 角色应可写: %+v", w)
	}
}

// TestAuthUserAdminRole 验证 userAdmin 可管理用户但不可读写数据。
func TestAuthUserAdminRole(t *testing.T) {
	s := newAuthTestServer(t)
	ua := authedConn(t, s, "ua", "app", "userAdmin")

	// 可管理用户（usersInfo）。
	if respValue(s.dispatchAs(ua, bson.D{{Key: "usersInfo", Value: int32(1)}, {Key: "$db", Value: "app"}}), "ok") != 1.0 {
		t.Error("userAdmin 应可执行 usersInfo")
	}
	// 不可读数据。
	if respValue(s.dispatchAs(ua, bson.D{{Key: "find", Value: "c"}, {Key: "$db", Value: "app"}}), "ok") != 0.0 {
		t.Error("userAdmin 不应可读数据")
	}
}

// TestAuthEndToEndSCRAMThenAuthorized 验证完整 SCRAM 认证后连接被授予角色权限。
func TestAuthEndToEndSCRAMThenAuthorized(t *testing.T) {
	s := newAuthTestServer(t)
	// bootstrap：创建带 readWrite 角色的用户。
	if respValue(createUserCmd(s, "app", "alice", "Str0ng!pw"), "ok") != 1.0 {
		t.Fatal("创建用户应成功")
	}

	cc := &connContext{}
	// 完整 SCRAM 握手（复用连接上下文）。
	client := auth.NewClient("alice", "Str0ng!pw")
	cFirst, _ := client.FirstMessage()
	start := s.dispatchAs(cc, bson.D{
		{Key: "saslStart", Value: 1}, {Key: "$db", Value: "app"},
		{Key: "mechanism", Value: auth.MechanismName},
		{Key: "payload", Value: base64.StdEncoding.EncodeToString([]byte(cFirst))},
	})
	convID := respValue(start, "conversationId")
	serverFirst := payloadString(respValue(start, "payload"))
	cFinal, _ := client.FinalMessage(serverFirst)
	cont := s.dispatchAs(cc, bson.D{
		{Key: "saslContinue", Value: 1}, {Key: "$db", Value: "app"},
		{Key: "conversationId", Value: convID},
		{Key: "payload", Value: base64.StdEncoding.EncodeToString([]byte(cFinal))},
	})
	if respValue(cont, "ok") != 1.0 {
		t.Fatalf("认证应成功: %+v", cont)
	}
	// 连接状态应被标记为已认证且携带角色。
	if !cc.authed {
		t.Fatal("认证成功后连接应标记 authed")
	}
	// 认证后可读写（readWrite 角色）。
	w := s.dispatchAs(cc, bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "app"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}},
	})
	if respValue(w, "ok") != 1.0 {
		t.Errorf("认证后 readWrite 用户应可写: %+v", w)
	}
}

// TestAuthDynamicRoleUpdate 验证角色变更后无需重连即时生效（动态角色）。
func TestAuthDynamicRoleUpdate(t *testing.T) {
	s := newAuthTestServer(t)
	// 初始为 read 角色，落库并建立已认证连接。
	conn := authedConn(t, s, "bob", "app", "read")

	// 初始：read 不可写。
	insert := bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "app"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}},
	}
	if respValue(s.dispatchAs(conn, insert), "ok") != 0.0 {
		t.Fatal("read 角色初始不应可写")
	}

	// 管理员将角色升级为 readWrite（直接更新 userStore，模拟 updateUser 效果）。
	if err := s.users.UpdateRoles("app", "bob", []string{"readWrite"}); err != nil {
		t.Fatalf("更新角色失败: %v", err)
	}

	// 同一连接（未重连）应立即获得写权限。
	if respValue(s.dispatchAs(conn, insert), "ok") != 1.0 {
		t.Error("角色升级为 readWrite 后同一连接应立即可写（动态角色未生效）")
	}
}

// TestRoleGrants 单元验证角色→权限映射。
func TestRoleGrants(t *testing.T) {
	cases := []struct {
		roles []string
		priv  privilege
		want  bool
	}{
		{[]string{"read"}, privRead, true},
		{[]string{"read"}, privWrite, false},
		{[]string{"readWrite"}, privWrite, true},
		{[]string{"userAdmin"}, privUserAdmin, true},
		{[]string{"userAdmin"}, privRead, false},
		{[]string{"root"}, privWrite, true},
		{[]string{"unknown"}, privRead, false},
		{nil, privRead, false},
	}
	for _, c := range cases {
		if got := roleGrants(c.roles, c.priv); got != c.want {
			t.Errorf("roleGrants(%v, %d)=%v，期望 %v", c.roles, c.priv, got, c.want)
		}
	}
}
