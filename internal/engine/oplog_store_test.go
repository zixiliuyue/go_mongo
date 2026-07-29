// Package engine 的持久化 oplog 测试。
//
// 覆盖：事件落盘与重启重放（nextTime 续接）、超出内存容量的磁盘断点续读、
// 崩溃后不丢已确认事件、记录编解码与尾部损坏截断、关闭幂等。
package engine

import (
	"os"
	"path/filepath"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// openEngineWithPersistentOplog 在指定目录打开引擎并启用持久化 oplog。
// 返回引擎与其底层 store，便于测试关闭后重开模拟重启。
func openEngineWithPersistentOplog(t *testing.T, dir string, capacity int) (*Engine, *storage.Store) {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	eng := New(store, nil)
	if err := eng.EnableOplogPersistent(dir, capacity); err != nil {
		t.Fatalf("启用持久化 oplog 失败: %v", err)
	}
	return eng, store
}

// TestPersistentOplogRestart 验证事件落盘后重启能重放并续接 opTime。
func TestPersistentOplogRestart(t *testing.T) {
	dir := t.TempDir()

	// 第一阶段：写入若干事件后关闭。
	eng1, store1 := openEngineWithPersistentOplog(t, dir, 100)
	c1 := eng1.Collection("test.c")
	c1.InsertOne(bson.M{"_id": 1, "v": "a"})
	c1.InsertOne(bson.M{"_id": 2, "v": "b"})
	c1.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": "a2"}})
	lastBefore := eng1.OplogLastOpTime()
	if lastBefore != 3 {
		t.Fatalf("关闭前 lastOpTime 应为 3，实际 %d", lastBefore)
	}
	if err := eng1.CloseOplog(); err != nil {
		t.Fatalf("关闭 oplog 失败: %v", err)
	}
	store1.Close()

	// 第二阶段：重开引擎，重放持久化 oplog。
	eng2, store2 := openEngineWithPersistentOplog(t, dir, 100)
	defer store2.Close()
	defer eng2.CloseOplog()

	// 重启后应能读到全部 3 条历史事件。
	events := eng2.OplogSince(0)
	if len(events) != 3 {
		t.Fatalf("重启后应重放 3 条事件，实际 %d", len(events))
	}
	if events[2].Op != opUpdate || events[2].Doc["v"] != "a2" {
		t.Fatalf("第三条事件应为 update v=a2，实际 %+v", events[2])
	}

	// 新写入应从 opTime=4 续接（不与历史冲突）。
	eng2.Collection("test.c").InsertOne(bson.M{"_id": 3})
	if eng2.OplogLastOpTime() != 4 {
		t.Fatalf("重启后新事件 opTime 应续接为 4，实际 %d", eng2.OplogLastOpTime())
	}
}

// TestPersistentOplogDiskFallback 验证请求起点超出内存窗口时从磁盘续读。
func TestPersistentOplogDiskFallback(t *testing.T) {
	dir := t.TempDir()
	// 内存容量仅 2，但磁盘保留全量。
	eng, store := openEngineWithPersistentOplog(t, dir, 2)
	defer store.Close()
	defer eng.CloseOplog()

	c := eng.Collection("test.c")
	for i := 1; i <= 5; i++ {
		c.InsertOne(bson.M{"_id": i})
	}

	// 内存只保留最近 2 条（opTime 4,5）。从 opTime=0 请求应触发磁盘回退，读到全部 5 条。
	all := eng.OplogSince(0)
	if len(all) != 5 {
		t.Fatalf("磁盘回退应读到全部 5 条，实际 %d", len(all))
	}
	// 从 opTime=4 请求（内存可覆盖）应只返回第 5 条。
	recent := eng.OplogSince(4)
	if len(recent) != 1 || recent[0].OpTime != 5 {
		t.Fatalf("内存快路径应只返回第 5 条，实际 %+v", recent)
	}
}

// TestOplogRecordCodec 验证磁盘记录编码可被 readAll 正确解码。
func TestOplogRecordCodec(t *testing.T) {
	dir := t.TempDir()
	store, entries, err := openOplogStore(dir, 100)
	if err != nil {
		t.Fatalf("打开 oplogStore 失败: %v", err)
	}
	defer store.close()
	if len(entries) != 0 {
		t.Fatalf("新建 oplogStore 应无历史事件，实际 %d", len(entries))
	}

	e1 := OplogEntry{OpTime: 1, Op: opInsert, Namespace: "d.c", DocKey: bson.M{"_id": 1}, Doc: bson.M{"_id": 1, "x": "y"}}
	if err := store.appendEntry(e1); err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	got, err := store.readAll()
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if len(got) != 1 || got[0].Namespace != "d.c" || got[0].Doc["x"] != "y" {
		t.Fatalf("解码结果异常: %+v", got)
	}
}

// TestOplogTailCorruption 验证尾部损坏的记录被截断（不影响前序有效记录）。
func TestOplogTailCorruption(t *testing.T) {
	dir := t.TempDir()
	store, _, err := openOplogStore(dir, 100)
	if err != nil {
		t.Fatalf("打开失败: %v", err)
	}
	store.appendEntry(OplogEntry{OpTime: 1, Op: opInsert, Namespace: "d.c", Doc: bson.M{"_id": 1}})
	store.appendEntry(OplogEntry{OpTime: 2, Op: opInsert, Namespace: "d.c", Doc: bson.M{"_id": 2}})
	store.close()

	// 向文件尾部追加垃圾字节，模拟半写/损坏。
	path := filepath.Join(dir, oplogFileName)
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	f.Write([]byte{0xDE, 0xAD, 0xBE, 0xEF, 0x10, 0x00, 0x00, 0x00, 0x01, 0x02})
	f.Close()

	// 重开后应只读到 2 条有效记录（损坏尾部被截断）。
	store2, entries, err := openOplogStore(dir, 100)
	if err != nil {
		t.Fatalf("重开失败: %v", err)
	}
	defer store2.close()
	if len(entries) != 2 {
		t.Fatalf("损坏截断后应保留 2 条有效记录，实际 %d", len(entries))
	}
}

// TestCloseOplogIdempotent 验证 CloseOplog 幂等（纯内存与持久化两种模式）。
func TestCloseOplogIdempotent(t *testing.T) {
	// 纯内存模式。
	memEng := newCSTestEngine(t)
	if err := memEng.CloseOplog(); err != nil {
		t.Fatalf("纯内存 CloseOplog 应无错: %v", err)
	}

	// 持久化模式：重复关闭应安全。
	dir := t.TempDir()
	eng, store := openEngineWithPersistentOplog(t, dir, 10)
	defer store.Close()
	if err := eng.CloseOplog(); err != nil {
		t.Fatalf("首次关闭失败: %v", err)
	}
	if err := eng.CloseOplog(); err != nil {
		t.Fatalf("重复关闭应无错: %v", err)
	}
}
