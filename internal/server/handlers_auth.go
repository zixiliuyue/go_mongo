// Package server 的认证与用户管理命令处理器。
//
// 用户管理命令：
//   - createUser:  创建用户（强口令校验 + SCRAM 凭据生成）
//   - updateUser:  修改口令 / 账户状态
//   - dropUser:    删除用户
//   - usersInfo:   查询用户信息（不含敏感密钥明文）
//
// 认证命令（SASL/SCRAM-SHA-256，跨两条命令完成四步握手）：
//   - saslStart:    携带 client-first，返回 server-first + conversationId
//   - saslContinue: 携带 client-final，校验后返回 server-final 并建立会话
//
// 所有认证事件均写入审计日志（成功/失败/协议违规），便于安全审计。
package server

import (
	"encoding/base64"
	"sync"
	"sync/atomic"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/gomongo/godb/internal/auth"
	"github.com/gomongo/godb/internal/errs"
)

// authConvManager 管理进行中的 SCRAM 会话（跨 saslStart/saslContinue）。
// 以自增 conversationId 标识，saslContinue 通过该 id 找回对应状态机。
type authConvManager struct {
	mu     sync.Mutex
	nextID int32
	convs  map[int32]*authConvEntry
}

// authConvEntry 是一条进行中的会话及其上下文。
type authConvEntry struct {
	conv *auth.Conversation
	db   string // 认证所属数据库
}

// newAuthConvManager 创建会话状态机管理器。
func newAuthConvManager() *authConvManager {
	return &authConvManager{convs: make(map[int32]*authConvEntry)}
}

// add 登记一条新会话并返回其 conversationId。
func (m *authConvManager) add(entry *authConvEntry) int32 {
	id := atomic.AddInt32(&m.nextID, 1)
	m.mu.Lock()
	m.convs[id] = entry
	m.mu.Unlock()
	return id
}

// get 按 id 取回会话。
func (m *authConvManager) get(id int32) (*authConvEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.convs[id]
	return e, ok
}

// remove 删除会话（认证结束或失败后清理，避免状态泄漏）。
func (m *authConvManager) remove(id int32) {
	m.mu.Lock()
	delete(m.convs, id)
	m.mu.Unlock()
}

// ---- 用户管理命令 ----

// handleCreateUser 处理 createUser 命令：
// {createUser: <user>, pwd: <password>, roles: [...], $db: <db>}。
func (s *Server) handleCreateUser(ctx *commandContext) bson.D {
	user, _ := lookup(ctx.command, "createUser").(string)
	pwd, _ := lookup(ctx.command, "pwd").(string)
	db := ctx.dbName
	if user == "" || pwd == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "createUser 需要非空的用户名与 pwd"))
	}

	// 强口令策略校验。
	if err := auth.DefaultPasswordPolicy().Validate(pwd); err != nil {
		s.auditAuth("createUser 口令策略不满足", db, user, false)
		return errorResponse(errs.Wrap(err, errs.CodeBadValue, "口令不满足复杂度要求"))
	}

	cred, err := auth.NewCredential(pwd, auth.DefaultIterationCount)
	if err != nil {
		return errorResponse(errs.Wrap(err, errs.CodeInternalError, "生成凭据失败"))
	}

	roles := parseRoles(lookup(ctx.command, "roles"))
	if err := s.users.CreateUser(db, user, cred, roles); err != nil {
		s.auditAuth("createUser 失败", db, user, false)
		return errorResponse(err)
	}
	s.log.Info("审计: 创建用户", "db", db, "user", user, "event", "createUser")
	return okResponse()
}

// handleUpdateUser 处理 updateUser：修改口令与/或账户状态。
// {updateUser: <user>, pwd?: <password>, status?: "active"|"disabled", $db: <db>}。
func (s *Server) handleUpdateUser(ctx *commandContext) bson.D {
	user, _ := lookup(ctx.command, "updateUser").(string)
	db := ctx.dbName
	if user == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "updateUser 需要非空用户名"))
	}

	// 修改口令（可选）。
	if pwdVal := lookup(ctx.command, "pwd"); pwdVal != nil {
		pwd, _ := pwdVal.(string)
		if err := auth.DefaultPasswordPolicy().Validate(pwd); err != nil {
			return errorResponse(errs.Wrap(err, errs.CodeBadValue, "口令不满足复杂度要求"))
		}
		cred, err := auth.NewCredential(pwd, auth.DefaultIterationCount)
		if err != nil {
			return errorResponse(errs.Wrap(err, errs.CodeInternalError, "生成凭据失败"))
		}
		if err := s.users.UpdateCredential(db, user, cred); err != nil {
			return errorResponse(err)
		}
		s.log.Info("审计: 更新用户口令", "db", db, "user", user, "event", "updateUser.pwd")
	}

	// 修改账户状态（可选）。
	if statusVal := lookup(ctx.command, "status"); statusVal != nil {
		status, _ := statusVal.(string)
		if status != string(StatusActive) && status != string(StatusDisabled) {
			return errorResponse(errs.New(errs.CodeBadValue, "status 只能是 active 或 disabled"))
		}
		if err := s.users.SetStatus(db, user, AccountStatus(status)); err != nil {
			return errorResponse(err)
		}
		s.log.Info("审计: 更新账户状态", "db", db, "user", user, "status", status, "event", "updateUser.status")
	}
	return okResponse()
}

// handleDropUser 处理 dropUser：{dropUser: <user>, $db: <db>}。
func (s *Server) handleDropUser(ctx *commandContext) bson.D {
	user, _ := lookup(ctx.command, "dropUser").(string)
	db := ctx.dbName
	if user == "" {
		return errorResponse(errs.New(errs.CodeBadValue, "dropUser 需要非空用户名"))
	}
	if err := s.users.DropUser(db, user); err != nil {
		return errorResponse(err)
	}
	s.log.Info("审计: 删除用户", "db", db, "user", user, "event", "dropUser")
	return okResponse()
}

// handleUsersInfo 处理 usersInfo：返回用户信息（不含 storedKey/serverKey 明文）。
// {usersInfo: <user>|1, $db: <db>}。
func (s *Server) handleUsersInfo(ctx *commandContext) bson.D {
	db := ctx.dbName
	val := lookup(ctx.command, "usersInfo")

	var records []*userRecord
	if name, ok := val.(string); ok {
		if rec, found := s.users.GetUser(db, name); found {
			records = append(records, rec)
		}
	} else {
		records = s.users.ListUsers(db)
	}

	arr := bson.A{}
	for _, rec := range records {
		arr = append(arr, bson.D{
			{Key: "_id", Value: rec.ID},
			{Key: "user", Value: rec.User},
			{Key: "db", Value: rec.DB},
			{Key: "status", Value: string(rec.Status)},
			{Key: "mechanisms", Value: bson.A{auth.MechanismName}},
			{Key: "roles", Value: rolesToArray(rec.Roles)},
		})
	}
	return bson.D{{Key: "users", Value: arr}, {Key: "ok", Value: 1.0}}
}

// ---- SASL/SCRAM 认证命令 ----

// handleSaslStart 处理 saslStart：
// {saslStart: 1, mechanism: "SCRAM-SHA-256", payload: <binary|base64>, $db: <db>}。
func (s *Server) handleSaslStart(ctx *commandContext) bson.D {
	db := ctx.dbName
	mechanism, _ := lookup(ctx.command, "mechanism").(string)
	if mechanism != auth.MechanismName {
		return errorResponse(errs.Newf(errs.CodeAuthenticationFailed, "不支持的认证机制: %s", mechanism))
	}
	payload, err := decodePayload(lookup(ctx.command, "payload"))
	if err != nil {
		return errorResponse(errs.Wrap(err, errs.CodeAuthenticationFailed, "payload 解析失败"))
	}

	// 会话的凭据查询：状态为 disabled 的账户视为不可认证。
	conv := auth.NewConversation(func(username string) (*auth.Credential, bool) {
		rec, ok := s.users.GetUser(db, username)
		if !ok || rec.Status != StatusActive {
			return nil, false
		}
		return &rec.Credential, true
	})

	serverFirst, err := conv.Step1(string(payload))
	if err != nil {
		s.auditAuth("saslStart 协议错误", db, conv.Username(), false)
		return errorResponse(errs.Wrap(err, errs.CodeAuthenticationFailed, "认证协议错误"))
	}

	convID := s.authConv.add(&authConvEntry{conv: conv, db: db})
	return bson.D{
		{Key: "conversationId", Value: convID},
		{Key: "done", Value: false},
		{Key: "payload", Value: []byte(serverFirst)},
		{Key: "ok", Value: 1.0},
	}
}

// handleSaslContinue 处理 saslContinue：
// {saslContinue: 1, conversationId: <id>, payload: <binary|base64>, $db: <db>}。
func (s *Server) handleSaslContinue(ctx *commandContext) bson.D {
	convID := int32(intFromCommand(lookup(ctx.command, "conversationId")))
	entry, ok := s.authConv.get(convID)
	if !ok {
		return errorResponse(errs.New(errs.CodeAuthenticationFailed, "会话不存在或已过期"))
	}
	payload, err := decodePayload(lookup(ctx.command, "payload"))
	if err != nil {
		return errorResponse(errs.Wrap(err, errs.CodeAuthenticationFailed, "payload 解析失败"))
	}

	serverFinal, err := entry.conv.Step2(string(payload))
	// 无论成败都清理会话状态机，防止重放同一 conversationId。
	s.authConv.remove(convID)
	if err != nil {
		s.auditAuth("认证失败", entry.db, entry.conv.Username(), false)
		return errorResponse(errs.Wrap(err, errs.CodeAuthenticationFailed, "认证失败"))
	}

	// 认证成功：建立会话并签发令牌。
	sess, err := s.sessions.Establish(entry.conv.Username())
	if err != nil {
		return errorResponse(errs.Wrap(err, errs.CodeInternalError, "建立会话失败"))
	}
	s.auditAuth("认证成功", entry.db, entry.conv.Username(), true)

	// 将认证身份绑定到当前连接，供后续命令的命令级鉴权使用。
	if ctx.conn != nil {
		ctx.conn.authed = true
		ctx.conn.username = entry.conv.Username()
		ctx.conn.authDB = entry.db
		if rec, ok := s.users.GetUser(entry.db, entry.conv.Username()); ok {
			ctx.conn.roles = rec.Roles
		}
	}

	return bson.D{
		{Key: "conversationId", Value: convID},
		{Key: "done", Value: true},
		{Key: "payload", Value: []byte(serverFinal)},
		{Key: "sessionToken", Value: sess.Token},
		{Key: "ok", Value: 1.0},
	}
}

// ---- 辅助函数 ----

// decodePayload 将 payload 统一解码为字节：支持二进制（[]byte/primitive.Binary）与 base64 字符串。
func decodePayload(v any) ([]byte, error) {
	switch p := v.(type) {
	case []byte:
		return p, nil
	case primitive.Binary:
		return p.Data, nil
	case string:
		// 兼容以 base64 字符串传输 payload 的客户端/测试。
		return base64.StdEncoding.DecodeString(p)
	default:
		return nil, errs.New(errs.CodeBadValue, "payload 类型非法")
	}
}

// parseRoles 解析 roles 数组（元素可为字符串或 {role, db} 文档，取 role 名）。
func parseRoles(v any) []string {
	arr, ok := toArray(v)
	if !ok {
		return nil
	}
	var roles []string
	for _, item := range arr {
		switch r := item.(type) {
		case string:
			roles = append(roles, r)
		default:
			if m, ok := toBSONM(item); ok {
				if name := asString(m["role"]); name != "" {
					roles = append(roles, name)
				}
			}
		}
	}
	return roles
}

// auditAuth 记录一条认证审计日志。success 标识事件结果。
func (s *Server) auditAuth(event, db, user string, success bool) {
	result := "failure"
	if success {
		result = "success"
	}
	s.log.Info("审计: 认证事件",
		"event", event,
		"db", db,
		"user", user,
		"result", result,
	)
}
