// Package storage 的 WAL 预写日志测试。
//
// 覆盖：
//   - 崩溃恢复：模拟“已写 WAL 但数据文件未落盘”的崩溃，重启后记录得以恢复；
//   - checkpoint：数据落盘后 WAL 被截断，重启不重复重放；
//   - CRC 截断：WAL 尾部损坏时停止重放，不污染恢复结果；
//   - 优雅关闭：Close 后 WAL 被 checkpoint，重启无残留重放。
package storage

import (
	"os"
	"path/filepath"
	"testing"
)

// openWALStore 打开一个启用 WAL 的存储实例。
func openWALStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(Options{Dir: dir, EnableWAL: true})
	if err != nil {
		t.Fatalf("打开 WAL 存储失败: %v", err)
	}
	return s
}

// TestWALCrashRecovery 模拟崩溃：向 WAL 追加记录但不写数据文件，
// 重启后这些记录应被恢复到 keydir。
func TestWALCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	s := openWALStore(t, dir)

	// 直接向 WAL 追加两条记录（绕过 appendRecord，模拟“已写 WAL、数据文件未落盘”）。
	if _, err := s.wal.append(false, []byte("k1"), []byte("v1")); err != nil {
		t.Fatalf("写 WAL 失败: %v", err)
	}
	if _, err := s.wal.append(false, []byte("k2"), []byte("v2")); err != nil {
		t.Fatalf("写 WAL 失败: %v", err)
	}
	if err := s.wal.sync(); err != nil {
		t.Fatalf("WAL 刷盘失败: %v", err)
	}
	// 模拟崩溃：不调用 Close（否则会 checkpoint 截断 WAL），仅关闭底层文件句柄。
	s.wal.close()
	s.activeFile.Close()

	// 重启：应从 WAL 恢复出 k1/k2。
	s2 := openWALStore(t, dir)
	defer s2.Close()

	for _, kv := range []struct{ k, v string }{{"k1", "v1"}, {"k2", "v2"}} {
		got, err := s2.Get([]byte(kv.k))
		if err != nil {
			t.Fatalf("恢复后读取 %s 失败: %v", kv.k, err)
		}
		if string(got) != kv.v {
			t.Errorf("恢复后 %s 期望 %s，实际 %s", kv.k, kv.v, got)
		}
	}
}

// TestWALCheckpointTruncates 验证 checkpoint（经 Sync）后 WAL 被截断，重启不重复重放。
func TestWALCheckpointTruncates(t *testing.T) {
	dir := t.TempDir()
	s := openWALStore(t, dir)

	if err := s.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	// Sync 会刷盘数据文件并 checkpoint 截断 WAL。
	if err := s.Sync(); err != nil {
		t.Fatalf("Sync 失败: %v", err)
	}

	// WAL 文件应被截断为 0 字节。
	info, err := os.Stat(filepath.Join(dir, walFileName))
	if err != nil {
		t.Fatalf("stat WAL 失败: %v", err)
	}
	if info.Size() != 0 {
		t.Errorf("checkpoint 后 WAL 应为空，实际 %d 字节", info.Size())
	}
	s.Close()
}

// TestWALCorruptTailTruncated 验证 WAL 尾部损坏时 replay 停止，不影响前面完好记录。
func TestWALCorruptTailTruncated(t *testing.T) {
	dir := t.TempDir()
	s := openWALStore(t, dir)
	s.wal.append(false, []byte("good"), []byte("v"))
	s.wal.sync()
	s.wal.close()
	s.activeFile.Close()

	// 向 WAL 追加一段损坏的垃圾字节（不满足 CRC）。
	walPath := filepath.Join(dir, walFileName)
	f, err := os.OpenFile(walPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("打开 WAL 追加失败: %v", err)
	}
	f.Write([]byte("garbage-corrupted-tail-not-a-valid-record"))
	f.Close()

	// 重启：good 记录应恢复，损坏尾部被安全跳过。
	s2 := openWALStore(t, dir)
	defer s2.Close()
	got, err := s2.Get([]byte("good"))
	if err != nil || string(got) != "v" {
		t.Errorf("应恢复完好记录 good=v，实际 got=%s err=%v", got, err)
	}
}

// TestWALGracefulCloseNoReplay 验证优雅 Close 后 WAL 被 checkpoint，重启无残留。
func TestWALGracefulCloseNoReplay(t *testing.T) {
	dir := t.TempDir()
	s := openWALStore(t, dir)
	s.Put([]byte("x"), []byte("1"))
	s.Close() // 优雅关闭：刷盘 + checkpoint 截断 WAL

	info, err := os.Stat(filepath.Join(dir, walFileName))
	if err != nil {
		t.Fatalf("stat WAL 失败: %v", err)
	}
	if info.Size() != 0 {
		t.Errorf("优雅关闭后 WAL 应为空，实际 %d 字节", info.Size())
	}

	// 重启后数据仍在（来自数据文件），且 WAL 无残留重放。
	s2 := openWALStore(t, dir)
	defer s2.Close()
	if got, err := s2.Get([]byte("x")); err != nil || string(got) != "1" {
		t.Errorf("重启后应读到 x=1，实际 got=%s err=%v", got, err)
	}
}

// TestWALDisabledNoFile 验证未启用 WAL 时不创建 WAL 文件、行为不变。
func TestWALDisabledNoFile(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(Options{Dir: dir}) // 默认 EnableWAL=false
	if err != nil {
		t.Fatalf("打开失败: %v", err)
	}
	defer s.Close()
	s.Put([]byte("k"), []byte("v"))

	if _, err := os.Stat(filepath.Join(dir, walFileName)); !os.IsNotExist(err) {
		t.Error("未启用 WAL 时不应创建 WAL 文件")
	}
	if s.wal != nil {
		t.Error("未启用 WAL 时 s.wal 应为 nil")
	}
}
