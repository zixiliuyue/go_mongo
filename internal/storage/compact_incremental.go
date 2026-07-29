// Package storage 的增量/分级压缩（incremental compaction）实现。
//
// 背景与动机：
//
//	既有 Compact 为“全量阻塞式”——一次性重写所有有效记录到新文件，锁持有时间与
//	数据总量成正比，只适合低峰期整体触发。本文件补充“增量压缩”：只挑选“垃圾比例”
//	（被覆盖/删除记录占比）超过阈值的只读旧文件进行回收，单次工作量与被选中文件的
//	有效数据量成正比，从而把长停顿拆成多次短停顿，更适合 24×7 服务的平稳运行。
//
// 术语：
//   - 只读旧文件：非 active 的已滚动数据文件，不再接收新写入，可安全整文件回收；
//   - 垃圾比例：1 - (该文件在 keydir 中仍被引用的记录字节 / 该文件磁盘总字节)。
//     比例越高说明该文件浪费空间越多，越值得优先回收。
//
// 回收单个文件的做法：将该文件中仍然“有效”（被 keydir 指向）的记录追加重写到
// active 文件（更新 keydir 指向新位置），随后关闭并删除该旧文件。
package storage

import (
	"os"
	"sort"

	"github.com/gomongo/godb/internal/errs"
)

// fileGarbage 描述单个数据文件的空间占用统计，用于分级压缩选择。
type fileGarbage struct {
	fileID    int     // 文件编号
	totalSize int64   // 磁盘总字节
	liveSize  int64   // 仍被 keydir 引用的记录字节
	ratio     float64 // 垃圾比例 = 1 - liveSize/totalSize
}

// CompactIncremental 执行一次增量压缩：仅回收垃圾比例 >= minGarbageRatio 的只读旧文件，
// 且单次最多回收 maxFiles 个文件（<=0 表示不限制）。返回本次实际回收的文件数。
//
// 与全量 Compact 的区别：不触碰 active 文件、按“垃圾最多者优先”择优回收、可限制单次
// 回收文件数以控制停顿时长；多次调用即可分批清理，避免一次性长阻塞。
func (s *Store) CompactIncremental(minGarbageRatio float64, maxFiles int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 统计各只读旧文件的垃圾比例，挑出达标者并按垃圾比例降序排序。
	candidates := s.garbageStats(minGarbageRatio)
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].ratio > candidates[j].ratio
	})
	if maxFiles > 0 && len(candidates) > maxFiles {
		candidates = candidates[:maxFiles]
	}

	reclaimed := 0
	for _, c := range candidates {
		if err := s.compactFile(c.fileID); err != nil {
			return reclaimed, err
		}
		reclaimed++
	}
	return reclaimed, nil
}

// garbageStats 计算所有只读旧文件（排除 active 文件）的空间占用统计，
// 返回垃圾比例达到 minGarbageRatio 的候选文件列表。调用方需持有写锁。
func (s *Store) garbageStats(minGarbageRatio float64) []fileGarbage {
	// 汇总每个文件在 keydir 中仍被引用的有效字节。
	live := make(map[int]int64)
	for _, ent := range s.keydir {
		live[ent.fileID] += int64(ent.size)
	}

	var out []fileGarbage
	for id, f := range s.readers {
		if id == s.activeID {
			continue // 跳过 active 文件（仍在写入，不整文件回收）
		}
		info, err := f.Stat()
		if err != nil || info.Size() == 0 {
			continue
		}
		total := info.Size()
		liveSize := live[id]
		ratio := 1 - float64(liveSize)/float64(total)
		if ratio >= minGarbageRatio {
			out = append(out, fileGarbage{fileID: id, totalSize: total, liveSize: liveSize, ratio: ratio})
		}
	}
	return out
}

// compactFile 回收单个只读旧文件：把其中仍有效的记录重写到 active 文件，
// 再关闭并删除该旧文件。调用方需持有写锁。
func (s *Store) compactFile(fileID int) error {
	// 收集该文件中仍被 keydir 引用的 key（快照，避免遍历中修改 map）。
	type liveKV struct {
		key   string
		value []byte
	}
	var lives []liveKV
	for k, ent := range s.keydir {
		if ent.fileID != fileID {
			continue
		}
		value, err := s.readValueAt(ent)
		if err != nil {
			return err
		}
		lives = append(lives, liveKV{key: k, value: value})
	}

	// 将有效记录重写到 active 文件（appendRecord 会更新 keydir 指向新位置）。
	for _, lv := range lives {
		if err := s.appendRecord([]byte(lv.key), lv.value, false); err != nil {
			return err
		}
	}
	if err := s.activeFile.Sync(); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "增量压缩后刷盘失败")
	}

	// 关闭并删除旧文件。此时其有效记录已全部迁移到 active 文件。
	if f, ok := s.readers[fileID]; ok {
		f.Close()
		delete(s.readers, fileID)
	}
	if err := os.Remove(s.dataFileName(fileID)); err != nil && !os.IsNotExist(err) {
		return errs.Wrap(err, errs.CodeInternalError, "删除已压缩文件失败")
	}
	return nil
}
