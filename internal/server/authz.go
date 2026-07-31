// Package server 的命令级鉴权（authorization / RBAC）。
//
// 背景：项目已实现 SCRAM-SHA-256 认证（authentication，“你是谁”），但此前
// roles 仅持久化、未做命令级权限校验（authorization，“你能做什么”）。本文件
// 补齐这一安全断层：在命令分发前，依据连接的认证身份与其角色，判定该命令是否
// 被允许执行，从而让 TLS + SCRAM + RBAC 形成完整的安全闭环。
//
// 设计要点与取舍：
//   - 鉴权默认关闭（AuthEnabled=false），以保持嵌入式/内网/开发场景的零摩擦，
//     并与既有行为和测试兼容；仅当显式开启时才强制校验。
//   - 认证状态绑定在连接（connContext）上：同一连接上成功完成 SCRAM 握手后，
//     后续命令即以该身份鉴权，符合 MongoDB “每连接认证” 的模型。
//   - 角色到权限采用最小内置角色集（read / readWrite / dbAdmin / userAdmin /
//     dbOwner / root），命令归类到权限类别后按角色授予的类别集合判定。
//   - Bootstrap 例外：当鉴权开启但目标库尚无任何用户时，允许无认证创建首个用户，
//     以便初始化管理员（对齐 MongoDB 的 localhost 例外精神）。
package server

import (
	"strings"

	"github.com/gomongo/godb/internal/errs"
)

// connContext 承载单个连接的认证状态。
// 每个连接在建立时创建一份，SCRAM 握手成功后被填充为已认证身份。
//
// 关于角色：连接只记录认证身份（用户名 + 认证库），不缓存角色快照。
// 鉴权时每次从 userStore 读取该用户的最新角色，从而支持“动态角色更新”——
// 管理员执行 updateUser 变更角色后，无需重启服务或重连即可对后续命令即时生效。
type connContext struct {
	authed   bool   // 是否已通过认证
	username string // 认证通过的用户名
	authDB   string // 认证所属数据库
}

// privilege 表示一类操作权限。
type privilege int

const (
	privRead      privilege = iota // 读：find/count/getMore/killCursors/aggregate/listIndexes/explain
	privWrite                      // 写：insert/update/delete/findAndModify/bulkWrite
	privDDL                        // 集合/索引结构变更：createIndexes/dropIndexes
	privUserAdmin                  // 用户管理：createUser/updateUser/dropUser/usersInfo
)

// freeCommands 是无需认证即可执行的命令（握手与认证握手本身）。
var freeCommands = map[string]bool{
	"hello":        true,
	"ismaster":     true,
	"ping":         true,
	"buildinfo":    true,
	"getlasterror": true,
	"saslstart":    true,
	"saslcontinue": true,
}

// commandPrivilege 将命令名（小写）映射到其所需权限类别。
// 未登记的命令返回 ok=false，鉴权时放行交由 dispatch 处理（通常返回 CommandNotFound）。
var commandPrivilege = map[string]privilege{
	"find":            privRead,
	"count":           privRead,
	"getmore":         privRead,
	"killcursors":     privRead,
	"aggregate":       privRead,
	"listindexes":     privRead,
	"explain":         privRead,
	"listdatabases":   privRead,
	"listcollections": privRead,
	"dbstats":         privRead,
	"collstats":       privRead,
	"serverstatus":    privRead,
	"insert":          privWrite,
	"update":          privWrite,
	"delete":          privWrite,
	"findandmodify":   privWrite,
	"bulkwrite":       privWrite,
	"createindexes":   privDDL,
	"dropindexes":     privDDL,
	"create":          privDDL,
	"drop":            privDDL,
	"backup":          privDDL,
	"restore":         privDDL,
	"createuser":      privUserAdmin,
	"updateuser":      privUserAdmin,
	"dropuser":        privUserAdmin,
	"usersinfo":       privUserAdmin,
}

// rolePrivileges 将内置角色映射到其授予的权限类别集合。
// 未知角色不授予任何权限（安全默认：拒绝优先）。
var rolePrivileges = map[string]map[privilege]bool{
	"read":      {privRead: true},
	"readwrite": {privRead: true, privWrite: true, privDDL: true},
	"dbadmin":   {privRead: true, privDDL: true},
	"useradmin": {privUserAdmin: true},
	"dbowner":   {privRead: true, privWrite: true, privDDL: true, privUserAdmin: true},
	"root":      {privRead: true, privWrite: true, privDDL: true, privUserAdmin: true},
}

// roleGrants 判定给定角色集合是否授予某项权限。
func roleGrants(roles []string, p privilege) bool {
	for _, r := range roles {
		if perms, ok := rolePrivileges[strings.ToLower(r)]; ok && perms[p] {
			return true
		}
	}
	return false
}

// authorize 在命令分发前执行命令级鉴权。
//
// 判定流程：
//  1. 鉴权未启用：直接放行（保持嵌入式/开发场景零摩擦）；
//  2. 免认证命令（握手/认证握手）：直接放行；
//  3. Bootstrap 例外：目标库尚无任何用户时，允许无认证 createUser 以初始化管理员；
//  4. 未认证连接：返回 Unauthorized（需先完成 SCRAM 认证）；
//  5. 已认证连接：按该命令所需权限类别与用户角色授予的类别集合判定，
//     不足则返回 Unauthorized。
func (s *Server) authorize(ctx *commandContext, name string) error {
	if !s.authEnabled {
		return nil
	}

	lower := strings.ToLower(name)
	if freeCommands[lower] {
		return nil
	}

	// Bootstrap 例外：允许在空用户库上创建首个用户。
	if lower == "createuser" && len(s.users.ListUsers(ctx.dbName)) == 0 {
		return nil
	}

	if !ctx.conn.authed {
		return errs.New(errs.CodeUnauthorized, "需要先认证才能执行该命令")
	}

	priv, known := commandPrivilege[lower]
	if !known {
		// 未登记权限的命令（如未知命令）放行，交由 dispatch 处理。
		return nil
	}
	// 动态角色：每次鉴权从 userStore 读取该用户最新角色，实现无需重连的实时生效。
	roles := s.currentRoles(ctx.conn)
	if !roleGrants(roles, priv) {
		return errs.Newf(errs.CodeUnauthorized, "用户 %q 无权执行命令 %q", ctx.conn.username, name)
	}
	return nil
}

// currentRoles 从 userStore 读取连接所认证用户的最新角色列表。
// 用户不存在（可能已被删除）时返回空角色，从而拒绝所有需要权限的命令。
func (s *Server) currentRoles(conn *connContext) []string {
	rec, ok := s.users.GetUser(conn.authDB, conn.username)
	if !ok {
		return nil
	}
	return rec.Roles
}
