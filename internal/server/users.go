// Package server 的用户存储：基于引擎的 system.users 集合持久化用户与 SCRAM 凭据。
//
// 用户文档遵循 MongoDB 约定存放于 "<db>.system.users"，以 "<db>.<user>" 作为 _id，
// 凭据以 SCRAM 格式（salt/iterations/storedKey/serverKey）嵌入。存储层复用引擎的
// CRUD 能力，因此用户数据同样受底层持久化与二级索引能力覆盖。
package server

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/auth"
	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/errs"
)

// userStore 封装对用户文档的读写。
type userStore struct {
	engine *engine.Engine
}

// newUserStore 创建用户存储。
func newUserStore(eng *engine.Engine) *userStore {
	return &userStore{engine: eng}
}

// AccountStatus 表示账户状态。
type AccountStatus string

const (
	// StatusActive 表示账户启用，可正常认证。
	StatusActive AccountStatus = "active"
	// StatusDisabled 表示账户被禁用，认证将被拒绝。
	StatusDisabled AccountStatus = "disabled"
)

// userRecord 是持久化的用户记录。
type userRecord struct {
	ID         string          // "<db>.<user>"
	DB         string          // 所属数据库
	User       string          // 用户名
	Status     AccountStatus   // 账户状态
	Credential auth.Credential // SCRAM 凭据
	Roles      []string        // 角色（保留字段，便于后续鉴权扩展）
}

// systemUsersNS 返回指定数据库的用户集合命名空间。
func systemUsersNS(db string) string {
	return db + ".system.users"
}

// userID 构造用户文档 _id："<db>.<user>"。
func userID(db, user string) string {
	return db + "." + user
}

// collection 返回用户集合句柄。
func (s *userStore) collection(db string) *engine.Collection {
	return s.engine.Collection(systemUsersNS(db))
}

// CreateUser 创建用户；用户已存在时返回 CodeUserAlreadyExists。
func (s *userStore) CreateUser(db, user string, cred *auth.Credential, roles []string) error {
	if _, ok := s.GetUser(db, user); ok {
		return errs.Newf(errs.CodeUserAlreadyExists, "用户已存在: %s", user)
	}
	doc := userRecordToDoc(&userRecord{
		ID:         userID(db, user),
		DB:         db,
		User:       user,
		Status:     StatusActive,
		Credential: *cred,
		Roles:      roles,
	})
	if _, err := s.collection(db).InsertOne(doc); err != nil {
		return err
	}
	return nil
}

// GetUser 读取用户记录；不存在时返回 (nil, false)。
func (s *userStore) GetUser(db, user string) (*userRecord, bool) {
	docs, err := s.collection(db).Find(bson.M{"_id": userID(db, user)}, 1)
	if err != nil || len(docs) == 0 {
		return nil, false
	}
	return docToUserRecord(docs[0]), true
}

// UpdateCredential 更新用户凭据（改密）；用户不存在时返回 CodeUserNotFound。
func (s *userStore) UpdateCredential(db, user string, cred *auth.Credential) error {
	if _, ok := s.GetUser(db, user); !ok {
		return errs.Newf(errs.CodeUserNotFound, "用户不存在: %s", user)
	}
	update := bson.M{"$set": bson.M{
		"credential": credentialToDoc(cred),
	}}
	_, err := s.collection(db).UpdateOne(bson.M{"_id": userID(db, user)}, update)
	return err
}

// UpdateRoles 更新用户角色；用户不存在时返回 CodeUserNotFound。
// 命令级鉴权在每次校验时从 userStore 读取最新角色，因此该更新对现有连接即时生效。
func (s *userStore) UpdateRoles(db, user string, roles []string) error {
	if _, ok := s.GetUser(db, user); !ok {
		return errs.Newf(errs.CodeUserNotFound, "用户不存在: %s", user)
	}
	_, err := s.collection(db).UpdateOne(
		bson.M{"_id": userID(db, user)},
		bson.M{"$set": bson.M{"roles": rolesToArray(roles)}},
	)
	return err
}

// SetStatus 更新账户状态（启用/禁用）。
func (s *userStore) SetStatus(db, user string, status AccountStatus) error {
	if _, ok := s.GetUser(db, user); !ok {
		return errs.Newf(errs.CodeUserNotFound, "用户不存在: %s", user)
	}
	_, err := s.collection(db).UpdateOne(
		bson.M{"_id": userID(db, user)},
		bson.M{"$set": bson.M{"status": string(status)}},
	)
	return err
}

// DropUser 删除用户；不存在时返回 CodeUserNotFound。
func (s *userStore) DropUser(db, user string) error {
	if _, ok := s.GetUser(db, user); !ok {
		return errs.Newf(errs.CodeUserNotFound, "用户不存在: %s", user)
	}
	_, err := s.collection(db).DeleteOne(bson.M{"_id": userID(db, user)})
	return err
}

// ListUsers 返回指定数据库下所有用户记录。
func (s *userStore) ListUsers(db string) []*userRecord {
	docs, err := s.collection(db).Find(bson.M{}, 0)
	if err != nil {
		return nil
	}
	out := make([]*userRecord, 0, len(docs))
	for _, d := range docs {
		out = append(out, docToUserRecord(d))
	}
	return out
}

// ---- 文档与结构体互转 ----

// credentialToDoc 将凭据转为可持久化的子文档。
func credentialToDoc(c *auth.Credential) bson.M {
	return bson.M{
		"mechanism":  c.Mechanism,
		"iterations": c.Iterations,
		"salt":       c.Salt,
		"storedKey":  c.StoredKey,
		"serverKey":  c.ServerKey,
	}
}

// userRecordToDoc 将用户记录转为存储文档。
func userRecordToDoc(r *userRecord) bson.M {
	return bson.M{
		"_id":        r.ID,
		"db":         r.DB,
		"user":       r.User,
		"status":     string(r.Status),
		"credential": credentialToDoc(&r.Credential),
		"roles":      rolesToArray(r.Roles),
	}
}

// rolesToArray 将角色切片转为 bson.A。
func rolesToArray(roles []string) bson.A {
	arr := bson.A{}
	for _, r := range roles {
		arr = append(arr, r)
	}
	return arr
}

// docToUserRecord 将存储文档还原为用户记录。
func docToUserRecord(doc bson.M) *userRecord {
	rec := &userRecord{
		ID:     asString(doc["_id"]),
		DB:     asString(doc["db"]),
		User:   asString(doc["user"]),
		Status: AccountStatus(asString(doc["status"])),
	}
	if credDoc, ok := toBSONM(doc["credential"]); ok {
		rec.Credential = docToCredential(credDoc)
	}
	if arr, ok := toArray(doc["roles"]); ok {
		for _, r := range arr {
			rec.Roles = append(rec.Roles, asString(r))
		}
	}
	return rec
}

// docToCredential 将子文档还原为凭据。
func docToCredential(m bson.M) auth.Credential {
	return auth.Credential{
		Mechanism:  asString(m["mechanism"]),
		Iterations: intFromCommand(m["iterations"]),
		Salt:       asString(m["salt"]),
		StoredKey:  asString(m["storedKey"]),
		ServerKey:  asString(m["serverKey"]),
	}
}

// asString 将任意值安全转为字符串，非字符串返回空串。
func asString(v any) string {
	s, _ := v.(string)
	return s
}
