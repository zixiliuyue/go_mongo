package storage

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// newTestStore 创建一个使用临时目录的存储引擎，测试结束自动清理。
func newTestStore(t *testing.T, maxFileSize int64) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(Options{Dir: dir, MaxFileSize: maxFileSize})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestPutGet 验证基本写入与读取。
func TestPutGet(t *testing.T) {
	s := newTestStore(t, 0)
	if err := s.Put([]byte("k1"), []byte("v1")); err != nil {
		t.Fatalf("Put 失败: %v", err)
	}
	got, err := s.Get([]byte("k1"))
	if err != nil {
		t.Fatalf("Get 失败: %v", err)
	}
	if string(got) != "v1" {
		t.Errorf("值不匹配: %s", got)
	}
}

// TestGetMissing 验证读取不存在的键返回错误。
func TestGetMissing(t *testing.T) {
	s := newTestStore(t, 0)
	if _, err := s.Get([]byte("none")); err == nil {
		t.Error("期望读取不存在键返回错误")
	}
}

// TestOverwrite 验证覆盖写入返回最新值。
func TestOverwrite(t *testing.T) {
	s := newTestStore(t, 0)
	s.Put([]byte("k"), []byte("old"))
	s.Put([]byte("k"), []byte("new"))
	got, _ := s.Get([]byte("k"))
	if string(got) != "new" {
		t.Errorf("期望覆盖后为 new, 实际 %s", got)
	}
	if s.Len() != 1 {
		t.Errorf("期望键数量为 1, 实际 %d", s.Len())
	}
}

// TestDelete 验证删除后读取不到。
func TestDelete(t *testing.T) {
	s := newTestStore(t, 0)
	s.Put([]byte("k"), []byte("v"))
	if err := s.Delete([]byte("k")); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := s.Get([]byte("k")); err == nil {
		t.Error("期望删除后读取失败")
	}
	// 删除不存在的键应幂等成功。
	if err := s.Delete([]byte("nope")); err != nil {
		t.Errorf("删除不存在键应成功: %v", err)
	}
}

// TestScan 验证遍历所有键值。
func TestScan(t *testing.T) {
	s := newTestStore(t, 0)
	s.Put([]byte("a"), []byte("1"))
	s.Put([]byte("b"), []byte("2"))

	count := 0
	err := s.Scan(func(kv KeyValue) error {
		count++
		return nil
	})
	if err != nil {
		t.Fatalf("Scan 失败: %v", err)
	}
	if count != 2 {
		t.Errorf("期望遍历 2 项, 实际 %d", count)
	}
}

// TestReopenRebuildIndex 验证重启后能通过重放数据文件恢复索引。
func TestReopenRebuildIndex(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	s.Put([]byte("persist"), []byte("data"))
	s.Delete([]byte("temp"))
	s.Put([]byte("temp"), []byte("x"))
	s.Delete([]byte("temp"))
	s.Close()

	// 重新打开，索引应从磁盘重建。
	s2, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	got, err := s2.Get([]byte("persist"))
	if err != nil || string(got) != "data" {
		t.Errorf("重启后应恢复 persist=data, 实际 %s err=%v", got, err)
	}
	if _, err := s2.Get([]byte("temp")); err == nil {
		t.Error("temp 已删除, 重启后不应存在")
	}
}

// TestRotate 验证达到单文件上限后滚动生成多个数据文件。
func TestRotate(t *testing.T) {
	dir := t.TempDir()
	// 设置极小的单文件上限，强制滚动。
	s, err := Open(Options{Dir: dir, MaxFileSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		key := []byte{byte('a' + i)}
		if err := s.Put(key, []byte("value-payload")); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()

	files, _ := filepath.Glob(filepath.Join(dir, "*.data"))
	if len(files) < 2 {
		t.Errorf("期望滚动出多个数据文件, 实际 %d", len(files))
	}
}

// TestCompact 验证压缩后回收空间且数据不变。
func TestCompact(t *testing.T) {
	s := newTestStore(t, 0)
	// 大量覆盖写入产生冗余数据。
	for i := 0; i < 100; i++ {
		s.Put([]byte("k"), []byte("v"))
	}
	s.Put([]byte("keep"), []byte("kept"))
	s.Delete([]byte("k"))

	if err := s.Compact(); err != nil {
		t.Fatalf("压缩失败: %v", err)
	}
	// 压缩后 keep 仍可读，k 已删除。
	got, err := s.Get([]byte("keep"))
	if err != nil || string(got) != "kept" {
		t.Errorf("压缩后 keep 数据丢失: %s err=%v", got, err)
	}
	if _, err := s.Get([]byte("k")); err == nil {
		t.Error("压缩后已删除键不应存在")
	}
}

// TestSyncOnWrite 验证开启同步写入选项时正常工作。
func TestSyncOnWrite(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(Options{Dir: dir, SyncOnWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatalf("同步写入失败: %v", err)
	}
	if err := s.Sync(); err != nil {
		t.Fatalf("Sync 失败: %v", err)
	}
}

// TestOpenInvalidDir 验证空目录参数报错。
func TestOpenInvalidDir(t *testing.T) {
	if _, err := Open(Options{Dir: ""}); err == nil {
		t.Error("期望空目录报错")
	}
}

// TestConcurrentPut 验证并发写入的安全性。
func TestConcurrentPut(t *testing.T) {
	s := newTestStore(t, 0)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			key := []byte{byte(n)}
			s.Put(key, []byte("v"))
		}(i)
	}
	wg.Wait()
	if s.Len() != 50 {
		t.Errorf("并发写入后期望 50 个键, 实际 %d", s.Len())
	}
}

// TestRecordEncodeDecode 验证记录编码与 CRC 校验。
func TestRecordEncodeDecode(t *testing.T) {
	rec := &record{timestamp: 123, key: []byte("k"), value: []byte("v")}
	data := rec.encode()
	crc, tombstone, ts, keySize, valueSize := decodeHeader(data[:headerSize])
	if tombstone || ts != 123 || keySize != 1 || valueSize != 1 {
		t.Errorf("解码头部错误: ts=%d keySize=%d valueSize=%d", ts, keySize, valueSize)
	}
	key := data[headerSize : headerSize+1]
	value := data[headerSize+1 : headerSize+2]
	if err := verifyCRC(data[:headerSize], key, value, crc); err != nil {
		t.Errorf("CRC 校验应通过: %v", err)
	}
	// 篡改数据后 CRC 应失败。
	if err := verifyCRC(data[:headerSize], []byte("x"), value, crc); err == nil {
		t.Error("篡改后 CRC 应失败")
	}
}

// TestReplayCorrupted 验证损坏文件尾部时截断重放。
func TestReplayCorrupted(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(Options{Dir: dir})
	s.Put([]byte("good"), []byte("data"))
	s.Close()

	// 向数据文件追加垃圾字节模拟损坏。
	path := filepath.Join(dir, "000000.data")
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	f.Write([]byte{1, 2, 3, 4, 5})
	f.Close()

	s2, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatalf("含损坏尾部的文件应能打开: %v", err)
	}
	defer s2.Close()
	got, err := s2.Get([]byte("good"))
	if err != nil || string(got) != "data" {
		t.Errorf("损坏后仍应恢复有效数据: %s err=%v", got, err)
	}
}
