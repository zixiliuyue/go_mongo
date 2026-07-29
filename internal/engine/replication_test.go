// Package engine 的主从复制测试。
//
// 覆盖：从节点单步同步 insert/update/delete、幂等重复重放、增量续拉、
// 后台复制循环启动/停止，以及 ApplyOplogEntry 的直接重放。
package engine

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// newReplTestEngine 打开临时存储并返回引擎（启用 oplog）。
func newReplTestEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(store, nil)
}

// TestReplicationSyncOnce 验证从节点单步同步能重放主节点的写事件。
func TestReplicationSyncOnce(t *testing.T) {
	primary := newReplTestEngine(t)
	secondary := newReplTestEngine(t)
	repl := NewReplicator(primary, secondary, 0)

	// 主节点写入。
	pc := primary.Collection("test.c")
	pc.InsertOne(bson.M{"_id": 1, "v": "a"})
	pc.InsertOne(bson.M{"_id": 2, "v": "b"})
	pc.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": "a2"}})
	pc.DeleteOne(bson.M{"_id": 2})

	// 从节点同步。
	applied, err := repl.SyncOnce()
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if applied != 4 {
		t.Fatalf("应重放 4 个事件，实际 %d", applied)
	}

	// 从节点数据应与主节点一致：_id=1 值为 a2，_id=2 已删除。
	sc := secondary.Collection("test.c")
	d1, _ := sc.FindOne(bson.M{"_id": 1})
	if d1 == nil || d1["v"] != "a2" {
		t.Fatalf("从节点 _id=1 应为 a2，实际 %v", d1)
	}
	if docs, _ := sc.Find(bson.M{"_id": 2}, 0); len(docs) != 0 {
		t.Fatal("从节点 _id=2 应已删除")
	}
}

// TestReplicationIncremental 验证多次同步只重放新增事件（增量续拉）。
func TestReplicationIncremental(t *testing.T) {
	primary := newReplTestEngine(t)
	secondary := newReplTestEngine(t)
	repl := NewReplicator(primary, secondary, 0)

	pc := primary.Collection("test.c")
	pc.InsertOne(bson.M{"_id": 1})
	if n, _ := repl.SyncOnce(); n != 1 {
		t.Fatalf("首次应重放 1 个，实际 %d", n)
	}
	// 无新事件：再次同步应为 0。
	if n, _ := repl.SyncOnce(); n != 0 {
		t.Fatalf("无新事件应重放 0 个，实际 %d", n)
	}
	// 新增一条：只重放新增。
	pc.InsertOne(bson.M{"_id": 2})
	if n, _ := repl.SyncOnce(); n != 1 {
		t.Fatalf("增量应重放 1 个，实际 %d", n)
	}
	if repl.LastAppliedOpTime() == 0 {
		t.Fatal("LastAppliedOpTime 应已推进")
	}
}

// TestReplicationIdempotent 验证重复重放同一批事件是幂等的。
func TestReplicationIdempotent(t *testing.T) {
	primary := newReplTestEngine(t)
	secondary := newReplTestEngine(t)

	pc := primary.Collection("test.c")
	pc.InsertOne(bson.M{"_id": 1, "v": 1})

	// 直接对同一事件重放两次。
	entries := primary.OplogSince(0)
	if err := secondary.ApplyOplogEntry(entries[0]); err != nil {
		t.Fatalf("首次重放失败: %v", err)
	}
	if err := secondary.ApplyOplogEntry(entries[0]); err != nil {
		t.Fatalf("重复重放失败: %v", err)
	}
	sc := secondary.Collection("test.c")
	docs, _ := sc.Find(bson.M{}, 0)
	if len(docs) != 1 {
		t.Fatalf("幂等重放后应只有 1 条，实际 %d", len(docs))
	}
}

// TestReplicationBackground 验证后台复制循环能自动追随主节点。
func TestReplicationBackground(t *testing.T) {
	primary := newReplTestEngine(t)
	secondary := newReplTestEngine(t)
	repl := NewReplicator(primary, secondary, 0)

	repl.Start(10*time.Millisecond, nil)
	defer repl.Stop()

	primary.Collection("test.c").InsertOne(bson.M{"_id": 1, "v": "x"})

	// 轮询等待从节点追上（最多 2 秒）。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if d, _ := secondary.Collection("test.c").FindOne(bson.M{"_id": 1}); d != nil {
			return // 成功追随
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("后台复制未能在超时内追随主节点")
}

// TestReplicationStartAfter 验证从指定 opTime 起点开始只复制之后的事件。
func TestReplicationStartAfter(t *testing.T) {
	primary := newReplTestEngine(t)
	secondary := newReplTestEngine(t)

	pc := primary.Collection("test.c")
	pc.InsertOne(bson.M{"_id": 1}) // 起点之前
	startAfter := primary.OplogLastOpTime()
	pc.InsertOne(bson.M{"_id": 2}) // 起点之后

	repl := NewReplicator(primary, secondary, startAfter)
	n, err := repl.SyncOnce()
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("应只复制起点之后的 1 个事件，实际 %d", n)
	}
	if docs, _ := secondary.Collection("test.c").Find(bson.M{"_id": 1}, 0); len(docs) != 0 {
		t.Fatal("起点之前的事件不应被复制")
	}
}
