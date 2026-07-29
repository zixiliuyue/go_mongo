// Package engine 的复制角色与故障提升测试。
//
// 覆盖：默认主节点可写、从节点只读拒绝各类写、Promote/Demote 切换、
// 复制重放不受只读限制、以及角色字符串。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// TestDefaultRolePrimaryWritable 验证引擎默认角色为 primary 且可写。
func TestDefaultRolePrimaryWritable(t *testing.T) {
	eng := newReplTestEngine(t)
	if !eng.IsPrimary() || eng.Role() != RolePrimary {
		t.Fatal("默认角色应为 primary")
	}
	if _, err := eng.Collection("test.c").InsertOne(bson.M{"_id": 1}); err != nil {
		t.Fatalf("主节点应可写: %v", err)
	}
}

// TestSecondaryReadOnly 验证从节点拒绝各类客户端写操作。
func TestSecondaryReadOnly(t *testing.T) {
	eng := newReplTestEngine(t)
	coll := eng.Collection("test.c")
	// 先以主身份写入一条基础数据。
	coll.InsertOne(bson.M{"_id": 1, "v": 1})

	// 降级为从节点。
	eng.Demote()
	if eng.IsPrimary() {
		t.Fatal("Demote 后不应为主节点")
	}

	// 各类写操作都应被拒绝且错误码为 NotWritablePrimary。
	if _, err := coll.InsertOne(bson.M{"_id": 2}); errs.CodeOf(err) != errs.CodeNotWritablePrimary {
		t.Fatalf("从节点 insert 应被拒绝，实际 %v", err)
	}
	if _, err := coll.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": 2}}); errs.CodeOf(err) != errs.CodeNotWritablePrimary {
		t.Fatalf("从节点 update 应被拒绝，实际 %v", err)
	}
	if _, err := coll.DeleteOne(bson.M{"_id": 1}); errs.CodeOf(err) != errs.CodeNotWritablePrimary {
		t.Fatalf("从节点 delete 应被拒绝，实际 %v", err)
	}
	if _, err := coll.FindAndModify(FindAndModifyOptions{Query: bson.M{"_id": 1}, Update: bson.M{"$set": bson.M{"v": 3}}}); errs.CodeOf(err) != errs.CodeNotWritablePrimary {
		t.Fatalf("从节点 findAndModify 应被拒绝，实际 %v", err)
	}

	// 读操作仍应正常。
	if docs, err := coll.Find(bson.M{}, 0); err != nil || len(docs) != 1 {
		t.Fatalf("从节点读应正常: docs=%d err=%v", len(docs), err)
	}
}

// TestSecondaryRejectsTxnCommit 验证从节点拒绝事务提交。
func TestSecondaryRejectsTxnCommit(t *testing.T) {
	eng := newReplTestEngine(t)
	eng.Demote()
	txn := eng.BeginTransaction()
	// 事务内缓冲写本身不落盘，允许；但提交应被拒绝。
	txn.Collection("test.c").InsertOne(bson.M{"_id": 1})
	if err := txn.Commit(); errs.CodeOf(err) != errs.CodeNotWritablePrimary {
		t.Fatalf("从节点事务提交应被拒绝，实际 %v", err)
	}
}

// TestReplicationBypassesReadOnly 验证复制重放不受从节点只读限制。
func TestReplicationBypassesReadOnly(t *testing.T) {
	primary := newReplTestEngine(t)
	secondary := newReplTestEngine(t)
	// 从节点降级为只读。
	secondary.Demote()

	primary.Collection("test.c").InsertOne(bson.M{"_id": 1, "v": "x"})
	repl := NewReplicator(primary, secondary, 0)
	if _, err := repl.SyncOnce(); err != nil {
		t.Fatalf("复制重放应绕过只读限制: %v", err)
	}
	// 从节点应通过复制拿到数据（尽管其为只读，复制重放不受限）。
	if d, _ := secondary.Collection("test.c").FindOne(bson.M{"_id": 1}); d == nil {
		t.Fatal("复制重放应成功写入从节点")
	}
}

// TestPromoteRestoresWritable 验证 Promote 后恢复可写。
func TestPromoteRestoresWritable(t *testing.T) {
	eng := newReplTestEngine(t)
	eng.Demote()
	if _, err := eng.Collection("test.c").InsertOne(bson.M{"_id": 1}); err == nil {
		t.Fatal("从节点应拒绝写")
	}
	eng.Promote()
	if _, err := eng.Collection("test.c").InsertOne(bson.M{"_id": 1}); err != nil {
		t.Fatalf("提升为主后应可写: %v", err)
	}
}

// TestReplRoleString 覆盖角色字符串表示。
func TestReplRoleString(t *testing.T) {
	if RolePrimary.String() != "primary" || RoleSecondary.String() != "secondary" {
		t.Fatal("角色字符串异常")
	}
	if ReplRole(99).String() != "unknown" {
		t.Fatal("未知角色应为 unknown")
	}
}
