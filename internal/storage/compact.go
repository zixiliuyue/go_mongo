// Package storage 的压缩（compaction）实现。
//
// 日志结构存储采用追加写，被覆盖与被删除的记录仍占用磁盘空间。
// Compact 将当前所有有效记录重写到全新的数据文件，并丢弃旧文件，
// 从而回收空间。压缩过程持写锁，保证与读写互斥，实现简单且安全。
package storage

import (
	"os"

	"github.com/gomongo/godb/internal/errs"
)

// Compact 执行一次全量压缩：
//  1. 读取 keydir 中所有有效记录的最新值；
//  2. 写入一组全新的数据文件；
//  3. 删除旧数据文件并切换到新文件集合。
//
// 该操作会短暂阻塞读写，适合在低峰期由后台任务触发。
func (s *Store) Compact() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 步骤一：快照当前所有有效键值。先读出到内存，避免边写边读同一文件。
	type kv struct {
		key   []byte
		value []byte
	}
	items := make([]kv, 0, len(s.keydir))
	for k, ent := range s.keydir {
		value, err := s.readValueAt(ent)
		if err != nil {
			return err
		}
		items = append(items, kv{key: []byte(k), value: value})
	}

	// 步骤二：记录旧文件编号，稍后删除。
	oldIDs := make(map[int]struct{}, len(s.readers))
	for id := range s.readers {
		oldIDs[id] = struct{}{}
	}
	oldReaders := s.readers

	// 步骤三：从一个更高的编号开始写新文件，避免与旧文件命名冲突。
	newBaseID := s.activeID + 1
	s.readers = make(map[int]*os.File)
	s.keydir = make(map[string]entry)
	s.activeID = newBaseID
	if err := s.openActiveFile(); err != nil {
		return err
	}

	// 步骤四：将所有有效记录重写入新文件（复用 appendRecord 的滚动逻辑）。
	for _, it := range items {
		if err := s.appendRecord(it.key, it.value, false); err != nil {
			return err
		}
	}
	if err := s.activeFile.Sync(); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "压缩后刷盘失败")
	}

	// 步骤五：关闭并删除旧文件。
	closed := make(map[*os.File]bool)
	for id, f := range oldReaders {
		if !closed[f] {
			f.Close()
			closed[f] = true
		}
		_ = os.Remove(s.dataFileName(id))
	}
	return nil
}
