// Package storage 的增量/分级压缩测试。
//
// 覆盖：垃圾比例统计、择优回收达标旧文件、maxFiles 限制、回收后数据完整可读，
// 以及低垃圾比例文件不被回收。
package storage

import (
	"fmt"
	"testing"
)

// newSmallFileStore 打开一个单文件上限很小的存储，便于触发文件滚动生成多个旧文件。
func newSmallFileStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(Options{Dir: t.TempDir(), MaxFileSize: 256})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestCompactIncrementalReclaims 验证增量压缩回收高垃圾比例的旧文件且数据不丢。
func TestCompactIncrementalReclaims(t *testing.T) {
	store := newSmallFileStore(t)

	// 写入较多 key 触发多次文件滚动，产生若干只读旧文件。
	for i := 0; i < 40; i++ {
		if err := store.Put([]byte(fmt.Sprintf("k%02d", i)), []byte("v-original-value")); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}
	// 覆盖前一半 key，使旧文件产生大量垃圾（被覆盖记录）。
	for i := 0; i < 20; i++ {
		if err := store.Put([]byte(fmt.Sprintf("k%02d", i)), []byte("v-new")); err != nil {
			t.Fatalf("覆盖写入失败: %v", err)
		}
	}

	// 以较低阈值增量压缩，应回收若干旧文件。
	reclaimed, err := store.CompactIncremental(0.1, 0)
	if err != nil {
		t.Fatalf("增量压缩失败: %v", err)
	}
	if reclaimed == 0 {
		t.Fatal("应至少回收 1 个旧文件")
	}

	// 回收后所有 key 仍可正确读取。
	for i := 0; i < 40; i++ {
		v, err := store.Get([]byte(fmt.Sprintf("k%02d", i)))
		if err != nil {
			t.Fatalf("回收后读取 k%02d 失败: %v", i, err)
		}
		want := "v-original-value"
		if i < 20 {
			want = "v-new"
		}
		if string(v) != want {
			t.Fatalf("k%02d 值错误: 期望 %q 实际 %q", i, want, string(v))
		}
	}
}

// TestCompactIncrementalMaxFiles 验证单次回收文件数受 maxFiles 限制。
func TestCompactIncrementalMaxFiles(t *testing.T) {
	store := newSmallFileStore(t)
	for i := 0; i < 40; i++ {
		store.Put([]byte(fmt.Sprintf("k%02d", i)), []byte("v-original-value"))
	}
	for i := 0; i < 40; i++ {
		store.Put([]byte(fmt.Sprintf("k%02d", i)), []byte("v2"))
	}
	// 限制单次最多回收 1 个文件。
	reclaimed, err := store.CompactIncremental(0.1, 1)
	if err != nil {
		t.Fatalf("增量压缩失败: %v", err)
	}
	if reclaimed != 1 {
		t.Fatalf("maxFiles=1 时应恰好回收 1 个，实际 %d", reclaimed)
	}
}

// TestCompactIncrementalHighThreshold 验证高阈值时低垃圾文件不被回收。
func TestCompactIncrementalHighThreshold(t *testing.T) {
	store := newSmallFileStore(t)
	// 只写入、不覆盖：旧文件几乎无垃圾。
	for i := 0; i < 20; i++ {
		store.Put([]byte(fmt.Sprintf("k%02d", i)), []byte("v-original-value"))
	}
	reclaimed, err := store.CompactIncremental(0.9, 0)
	if err != nil {
		t.Fatalf("增量压缩失败: %v", err)
	}
	if reclaimed != 0 {
		t.Fatalf("高阈值下无垃圾文件应回收 0 个，实际 %d", reclaimed)
	}
}
