// Package engine 的多文档事务测试。
//
// 覆盖：提交原子生效、中止整体回滚、事务外不可见未提交写、读己之写、
// 提交唯一键冲突、以及已提交/已中止后再操作报错。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/storage"
)

// newTxnTestEngine 打开临时存储并返回引擎，供事务测试复用。
func newTxnTestEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(store, nil)
}

// TestTxnWriteConflictOnUpdate 验证事务读改的文档被并发改写后提交报写写冲突。
func TestTxnWriteConflictOnUpdate(t *testing.T) {
	eng := newTxnTestEngine(t)
	base := eng.Collection("t.c")
	base.InsertOne(bson.M{"_id": 1, "v": 1})

	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	// 事务读改 _id=1（记录读版本）。
	if _, err := tc.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": 2}}); err != nil {
		t.Fatalf("事务更新失败: %v", err)
	}
	// 提交前，另一路径并发改写同一文档。
	if _, err := base.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": 99}}); err != nil {
		t.Fatalf("并发改写失败: %v", err)
	}
	// 提交应因写写冲突失败，且数据保持并发写的结果（事务未落盘）。
	err := txn.Commit()
	if err == nil {
		t.Fatal("提交应因写写冲突失败")
	}
	if errs.CodeOf(err) != errs.CodeWriteConflict {
		t.Fatalf("应为 WriteConflict，实际码 %d", errs.CodeOf(err))
	}
	got, _ := base.FindOne(bson.M{"_id": 1})
	if intFromAny(got["v"]) != 99 {
		t.Fatalf("冲突事务不应落盘，v 应为 99，实际 %v", got["v"])
	}
}

// TestTxnWriteConflictOnDelete 验证事务读改的文档被并发删除后提交报写写冲突。
func TestTxnWriteConflictOnDelete(t *testing.T) {
	eng := newTxnTestEngine(t)
	base := eng.Collection("t.c")
	base.InsertOne(bson.M{"_id": 1, "v": 1})

	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	if _, err := tc.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": 2}}); err != nil {
		t.Fatalf("事务更新失败: %v", err)
	}
	// 并发删除该文档。
	if _, err := base.DeleteOne(bson.M{"_id": 1}); err != nil {
		t.Fatalf("并发删除失败: %v", err)
	}
	if err := txn.Commit(); errs.CodeOf(err) != errs.CodeWriteConflict {
		t.Fatalf("并发删除应触发写写冲突，实际 %v", err)
	}
}

// TestTxnNoConflictCommits 验证无并发修改时读改事务能正常提交。
func TestTxnNoConflictCommits(t *testing.T) {
	eng := newTxnTestEngine(t)
	base := eng.Collection("t.c")
	base.InsertOne(bson.M{"_id": 1, "v": 1})
	base.InsertOne(bson.M{"_id": 2, "v": 1})

	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	// 事务改 _id=1，并发改一个无关文档 _id=2（不在读集）。
	tc.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": 5}})
	base.UpdateOne(bson.M{"_id": 2}, bson.M{"$set": bson.M{"v": 9}})

	if err := txn.Commit(); err != nil {
		t.Fatalf("无冲突事务应提交成功: %v", err)
	}
	got, _ := base.FindOne(bson.M{"_id": 1})
	if intFromAny(got["v"]) != 5 {
		t.Fatalf("提交后 _id=1 应为 5，实际 %v", got["v"])
	}
}

// TestTxnCommitAtomic 验证事务提交后所有写入原子生效。
func TestTxnCommitAtomic(t *testing.T) {
	eng := newTxnTestEngine(t)
	txn := eng.BeginTransaction()
	tc := txn.Collection("bank.accounts")
	if _, err := tc.InsertOne(bson.M{"_id": "a", "bal": 100}); err != nil {
		t.Fatalf("插入 a 失败: %v", err)
	}
	if _, err := tc.InsertOne(bson.M{"_id": "b", "bal": 0}); err != nil {
		t.Fatalf("插入 b 失败: %v", err)
	}

	// 提交前，事务外读不到任何数据。
	base := eng.Collection("bank.accounts")
	if docs, _ := base.Find(bson.M{}, 0); len(docs) != 0 {
		t.Fatalf("提交前事务外不应可见，实际 %d 条", len(docs))
	}

	if err := txn.Commit(); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	docs, _ := base.Find(bson.M{}, 0)
	if len(docs) != 2 {
		t.Fatalf("提交后应有 2 条，实际 %d 条", len(docs))
	}
}

// TestTxnAbortRollback 验证中止事务后全部写入被丢弃。
func TestTxnAbortRollback(t *testing.T) {
	eng := newTxnTestEngine(t)
	base := eng.Collection("t.c")
	if _, err := base.InsertOne(bson.M{"_id": 1, "v": "orig"}); err != nil {
		t.Fatalf("预置失败: %v", err)
	}

	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	if _, err := tc.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": "changed"}}); err != nil {
		t.Fatalf("事务更新失败: %v", err)
	}
	if _, err := tc.InsertOne(bson.M{"_id": 2, "v": "new"}); err != nil {
		t.Fatalf("事务插入失败: %v", err)
	}
	if err := txn.Abort(); err != nil {
		t.Fatalf("中止失败: %v", err)
	}

	// 中止后：原文档不变，新增文档不存在。
	got, _ := base.FindOne(bson.M{"_id": 1})
	if got["v"] != "orig" {
		t.Fatalf("中止后原文档应不变，实际 %v", got["v"])
	}
	if docs, _ := base.Find(bson.M{"_id": 2}, 0); len(docs) != 0 {
		t.Fatal("中止后不应存在新增文档")
	}
}

// TestTxnReadYourOwnWrites 验证事务内可读到自身尚未提交的写入。
func TestTxnReadYourOwnWrites(t *testing.T) {
	eng := newTxnTestEngine(t)
	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	if _, err := tc.InsertOne(bson.M{"_id": 1, "v": 10}); err != nil {
		t.Fatalf("插入失败: %v", err)
	}
	if _, err := tc.UpdateOne(bson.M{"_id": 1}, bson.M{"$inc": bson.M{"v": 5}}); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	docs, err := tc.Find(bson.M{"_id": 1}, 0)
	if err != nil {
		t.Fatalf("事务内查询失败: %v", err)
	}
	if len(docs) != 1 || intFromAny(docs[0]["v"]) != 15 {
		t.Fatalf("读己之写结果异常: %v", docs)
	}
	_ = txn.Abort()
}

// TestTxnCommitDuplicateConflict 验证提交时目标 _id 已被其他写入占用则整体失败。
func TestTxnCommitDuplicateConflict(t *testing.T) {
	eng := newTxnTestEngine(t)
	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	if _, err := tc.InsertOne(bson.M{"_id": 1, "v": "txn"}); err != nil {
		t.Fatalf("事务插入失败: %v", err)
	}
	// 事务提交前，另一路径直接写入相同 _id，制造冲突。
	if _, err := eng.Collection("t.c").InsertOne(bson.M{"_id": 1, "v": "direct"}); err != nil {
		t.Fatalf("直接写入失败: %v", err)
	}
	if err := txn.Commit(); err == nil {
		t.Fatal("提交应因唯一键冲突失败")
	}
}

// TestTxnDeleteAndVisibility 验证事务内删除对事务外不可见，提交后才生效。
func TestTxnDeleteAndVisibility(t *testing.T) {
	eng := newTxnTestEngine(t)
	base := eng.Collection("t.c")
	if _, err := base.InsertOne(bson.M{"_id": 1}); err != nil {
		t.Fatalf("预置失败: %v", err)
	}
	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	if n, err := tc.DeleteOne(bson.M{"_id": 1}); err != nil || n != 1 {
		t.Fatalf("事务删除异常: n=%d err=%v", n, err)
	}
	// 事务外仍可见。
	if docs, _ := base.Find(bson.M{}, 0); len(docs) != 1 {
		t.Fatal("提交前事务外仍应可见")
	}
	if err := txn.Commit(); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if docs, _ := base.Find(bson.M{}, 0); len(docs) != 0 {
		t.Fatal("提交后应已删除")
	}
}

// TestTxnUpdateManyDeleteMany 验证事务内的 UpdateMany 与 DeleteMany。
func TestTxnUpdateManyDeleteMany(t *testing.T) {
	eng := newTxnTestEngine(t)
	base := eng.Collection("t.c")
	for i := 0; i < 3; i++ {
		base.InsertOne(bson.M{"_id": i, "g": "x", "v": 0})
	}
	txn := eng.BeginTransaction()
	tc := txn.Collection("t.c")
	if n, err := tc.UpdateMany(bson.M{"g": "x"}, bson.M{"$set": bson.M{"v": 1}}); err != nil || n != 3 {
		t.Fatalf("UpdateMany 异常: n=%d err=%v", n, err)
	}
	if n, err := tc.DeleteMany(bson.M{"g": "x"}); err != nil || n != 3 {
		t.Fatalf("DeleteMany 异常: n=%d err=%v", n, err)
	}
	if err := txn.Commit(); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if docs, _ := base.Find(bson.M{}, 0); len(docs) != 0 {
		t.Fatalf("提交后应全部删除，实际 %d", len(docs))
	}
}

// TestTxnUseAfterFinish 验证已提交/已中止事务再操作返回错误。
func TestTxnUseAfterFinish(t *testing.T) {
	eng := newTxnTestEngine(t)
	txn := eng.BeginTransaction()
	if err := txn.Commit(); err != nil {
		t.Fatalf("空事务提交失败: %v", err)
	}
	if _, err := txn.Collection("t.c").InsertOne(bson.M{"_id": 1}); err == nil {
		t.Fatal("已提交事务再插入应报错")
	}
	if err := txn.Abort(); err == nil {
		t.Fatal("已提交事务再中止应报错")
	}
	// 已提交事务再更新/删除/查询也应报错。
	if _, err := txn.Collection("t.c").UpdateOne(bson.M{}, bson.M{}); err == nil {
		t.Fatal("已提交事务再更新应报错")
	}
	if _, err := txn.Collection("t.c").DeleteOne(bson.M{}); err == nil {
		t.Fatal("已提交事务再删除应报错")
	}
	if _, err := txn.Collection("t.c").Find(bson.M{}, 0); err == nil {
		t.Fatal("已提交事务再查询应报错")
	}
}
