// Package storage 的核心存储引擎实现。
//
// Store 管理一组数据文件与内存 keydir 索引，提供并发安全的
// Put / Get / Delete / Scan 接口。写入追加到 active 文件，
// 超过阈值后滚动（rotate）为只读的旧文件并新建 active 文件。
package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gomongo/godb/internal/errs"
)

// entry 是 keydir 中的索引项，指向某个 key 最新记录在磁盘上的位置。
type entry struct {
	fileID    int   // 数据文件编号
	offset    int64 // 记录在文件中的起始偏移
	size      int   // 记录总长度（含头部）
	timestamp int64 // 记录写入时间戳
}

// Store 是日志结构存储引擎的主体。
type Store struct {
	mu sync.RWMutex // 保护 keydir 与文件切换的读写锁

	dir         string // 数据目录
	maxFileSize int64  // 单个数据文件的最大字节数
	syncOnWrite bool   // 是否每次写入后 fsync

	keydir map[string]entry // 内存索引：key -> 最新记录位置

	activeFile   *os.File         // 当前用于追加写入的活动文件
	activeID     int              // 活动文件编号
	activeOffset int64            // 活动文件当前写偏移
	readers      map[int]*os.File // 已打开的只读文件句柄缓存（含活动文件）

	wal *WAL // 预写日志；nil 表示未启用 WAL
}

// Options 是打开存储引擎的可选参数。
type Options struct {
	Dir         string // 数据目录
	MaxFileSize int64  // 单文件大小上限（字节），<=0 时使用默认值
	SyncOnWrite bool   // 是否同步刷盘
	EnableWAL   bool   // 是否启用预写日志（WAL），提供更强的崩溃恢复保证
}

const defaultMaxFileSize = 128 << 20 // 默认单文件上限 128MB

// Open 打开（或创建）指定目录下的存储引擎，并通过重放已有数据文件重建 keydir。
func Open(opts Options) (*Store, error) {
	if opts.Dir == "" {
		return nil, errs.New(errs.CodeBadValue, "数据目录不能为空")
	}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "创建数据目录失败")
	}
	maxSize := opts.MaxFileSize
	if maxSize <= 0 {
		maxSize = defaultMaxFileSize
	}

	s := &Store{
		dir:         opts.Dir,
		maxFileSize: maxSize,
		syncOnWrite: opts.SyncOnWrite,
		keydir:      make(map[string]entry),
		readers:     make(map[int]*os.File),
	}

	// 重建索引：扫描目录中已有的数据文件并重放。
	if err := s.loadExisting(); err != nil {
		return nil, err
	}
	// 创建（或复用）活动文件用于后续写入。
	if err := s.openActiveFile(); err != nil {
		return nil, err
	}
	// 启用 WAL 时：打开 WAL 段并做崩溃恢复（重放数据文件后补齐 WAL 中遗漏的记录）。
	if opts.EnableWAL {
		if err := s.initWAL(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// initWAL 打开 WAL 段，重放其中的记录以补齐数据文件可能遗漏的写入，
// 随后做一次 checkpoint：将恢复出的记录确保落入数据文件并截断 WAL。
//
// 恢复语义：数据文件重放已重建 keydir；WAL 中 LSN 更“新”的记录（数据文件未落盘的）
// 会通过 appendRecord 补写到数据文件，从而实现“已写 WAL 即不丢失”的崩溃恢复保证。
func (s *Store) initWAL() error {
	wal, err := openWAL(s.dir)
	if err != nil {
		return err
	}
	s.wal = wal

	entries, err := wal.replay()
	if err != nil {
		return err
	}
	// 补齐：将 WAL 记录重新应用到数据文件与 keydir。
	// 数据文件重放已恢复大部分记录，这里对 WAL 中的记录再应用一次即可保证不丢失；
	// 由于键值以“最后写入者胜出”覆盖，重复应用是幂等安全的。
	recovered := 0
	for _, e := range entries {
		if err := s.appendRecord(e.key, e.value, e.tombstone); err != nil {
			return err
		}
		recovered++
	}
	// 恢复完成后，数据文件已包含全部 WAL 记录，刷盘并 checkpoint 截断 WAL。
	if recovered > 0 {
		if err := s.activeFile.Sync(); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "WAL 恢复后数据文件刷盘失败")
		}
	}
	return s.wal.checkpoint()
}

// dataFileName 返回指定编号数据文件的完整路径。
func (s *Store) dataFileName(id int) string {
	return filepath.Join(s.dir, fmt.Sprintf("%06d.data", id))
}

// loadExisting 扫描目录下所有 .data 文件，按编号顺序重放以重建 keydir。
func (s *Store) loadExisting() error {
	files, err := filepath.Glob(filepath.Join(s.dir, "*.data"))
	if err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "扫描数据文件失败")
	}
	ids := parseFileIDs(files)
	sort.Ints(ids) // 按编号从小到大重放，保证后写记录覆盖先写记录

	for _, id := range ids {
		if err := s.replayFile(id); err != nil {
			return err
		}
	}
	// 活动文件编号取最大编号；无文件时从 0 开始。
	if len(ids) > 0 {
		s.activeID = ids[len(ids)-1]
	}
	return nil
}

// parseFileIDs 从文件路径列表中解析出数据文件编号列表。
func parseFileIDs(files []string) []int {
	ids := make([]int, 0, len(files))
	for _, f := range files {
		base := filepath.Base(f)
		name := strings.TrimSuffix(base, ".data")
		if id, err := strconv.Atoi(name); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// replayFile 顺序读取一个数据文件的全部记录，更新 keydir。
// 遇到 CRC 校验失败视为文件尾部损坏，停止重放该文件（截断语义）。
func (s *Store) replayFile(id int) error {
	f, err := os.Open(s.dataFileName(id))
	if err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "打开数据文件失败")
	}
	// 只读文件句柄缓存，供后续随机读复用。
	s.readers[id] = f

	var offset int64
	head := make([]byte, headerSize)
	for {
		// 读取定长头部；读到文件尾正常结束。
		n, rerr := f.ReadAt(head, offset)
		if n < headerSize || rerr != nil {
			break
		}
		crc, tombstone, ts, keySize, valueSize := decodeHeader(head)

		// 读取 key 与 value。
		key := make([]byte, keySize)
		value := make([]byte, valueSize)
		if _, err := f.ReadAt(key, offset+headerSize); err != nil {
			break
		}
		if valueSize > 0 {
			if _, err := f.ReadAt(value, offset+headerSize+int64(keySize)); err != nil {
				break
			}
		}
		// 完整性校验，失败则认为尾部损坏并停止。
		if verifyCRC(head, key, value, crc) != nil {
			break
		}

		total := headerSize + int(keySize) + int(valueSize)
		if tombstone {
			delete(s.keydir, string(key))
		} else {
			s.keydir[string(key)] = entry{fileID: id, offset: offset, size: total, timestamp: ts}
		}
		offset += int64(total)
	}
	return nil
}

// openActiveFile 以追加模式打开活动文件；若不存在则创建。
func (s *Store) openActiveFile() error {
	// 若重放阶段已为该编号打开了只读句柄，先关闭以避免句柄泄漏。
	if old, ok := s.readers[s.activeID]; ok {
		old.Close()
		delete(s.readers, s.activeID)
	}
	path := s.dataFileName(s.activeID)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "打开活动文件失败")
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return errs.Wrap(err, errs.CodeInternalError, "获取活动文件信息失败")
	}
	s.activeFile = f
	s.activeOffset = info.Size()
	s.readers[s.activeID] = f // 活动文件同时可用于随机读
	return nil
}

// Put 写入一个键值对。写入以追加方式落盘并更新内存索引。
// 启用 WAL 时先写 WAL 再写数据文件，保证崩溃可恢复。
func (s *Store) Put(key, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.logWAL(false, key, value); err != nil {
		return err
	}
	return s.appendRecord(key, value, false)
}

// Delete 删除一个键：写入墓碑记录并从 keydir 移除。
func (s *Store) Delete(key []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.keydir[string(key)]; !ok {
		return nil // 不存在则视为删除成功（幂等）
	}
	if err := s.logWAL(true, key, nil); err != nil {
		return err
	}
	return s.appendRecord(key, nil, true)
}

// logWAL 在启用 WAL 时向日志追加一条记录。syncOnWrite 为 true 时同步刷盘 WAL，
// 以提供 journaling 级别的持久化保证（记录先于数据文件持久化）。
func (s *Store) logWAL(tombstone bool, key, value []byte) error {
	if s.wal == nil {
		return nil
	}
	if _, err := s.wal.append(tombstone, key, value); err != nil {
		return err
	}
	if s.syncOnWrite {
		return s.wal.sync()
	}
	return nil
}

// appendRecord 是写入的内部实现，调用前必须持有写锁。
func (s *Store) appendRecord(key, value []byte, tombstone bool) error {
	rec := &record{
		tombstone: tombstone,
		timestamp: time.Now().UnixNano(),
		key:       key,
		value:     value,
	}
	data := rec.encode()

	// 若写入后超过单文件上限，先滚动到新文件。
	if s.activeOffset+int64(len(data)) > s.maxFileSize && s.activeOffset > 0 {
		if err := s.rotate(); err != nil {
			return err
		}
	}

	n, err := s.activeFile.Write(data)
	if err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "写入记录失败")
	}
	if s.syncOnWrite {
		if err := s.activeFile.Sync(); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "刷盘失败")
		}
	}

	offset := s.activeOffset
	s.activeOffset += int64(n)

	if tombstone {
		delete(s.keydir, string(key))
	} else {
		s.keydir[string(key)] = entry{fileID: s.activeID, offset: offset, size: n, timestamp: rec.timestamp}
	}
	return nil
}

// rotate 将当前活动文件转为只读旧文件，并创建编号 +1 的新活动文件。
func (s *Store) rotate() error {
	// 旧活动文件保留在 readers 中供随机读，无需关闭。
	s.activeID++
	return s.openActiveFile()
}

// Get 根据 key 读取最新的 value。key 不存在时返回 CodeNamespaceNotFound。
func (s *Store) Get(key []byte) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ent, ok := s.keydir[string(key)]
	if !ok {
		return nil, errs.New(errs.CodeNamespaceNotFound, "键不存在")
	}
	return s.readValueAt(ent)
}

// readValueAt 根据索引项从磁盘读取记录的 value。
func (s *Store) readValueAt(ent entry) ([]byte, error) {
	reader, ok := s.readers[ent.fileID]
	if !ok {
		return nil, errs.New(errs.CodeInternalError, "数据文件句柄缺失")
	}
	buf := make([]byte, ent.size)
	if _, err := reader.ReadAt(buf, ent.offset); err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "读取记录失败")
	}
	_, _, _, keySize, valueSize := decodeHeader(buf[:headerSize])
	start := headerSize + int(keySize)
	value := make([]byte, valueSize)
	copy(value, buf[start:start+int(valueSize)])
	return value, nil
}

// KeyValue 是扫描时返回的键值对。
type KeyValue struct {
	Key   []byte
	Value []byte
}

// Scan 遍历所有有效键值对，对每一项调用 fn。fn 返回 error 时中止遍历。
// 为避免长时间持锁，先在读锁内快照索引项，再在锁外读取磁盘数据。
// 遍历顺序按记录的写入位置（fileID, offset）稳定排序，即日志结构存储的写入
// 顺序，保证扫描结果确定可复现（避免 Go map 迭代的随机性）。
func (s *Store) Scan(fn func(kv KeyValue) error) error {
	s.mu.RLock()
	type keyEntry struct {
		key string
		ent entry
	}
	items := make([]keyEntry, 0, len(s.keydir))
	for k, v := range s.keydir {
		items = append(items, keyEntry{key: k, ent: v})
	}
	s.mu.RUnlock()

	// 按写入位置排序：先按文件编号，再按文件内偏移，得到稳定的写入顺序。
	sort.Slice(items, func(i, j int) bool {
		if items[i].ent.fileID != items[j].ent.fileID {
			return items[i].ent.fileID < items[j].ent.fileID
		}
		return items[i].ent.offset < items[j].ent.offset
	})

	for _, it := range items {
		// 读取时再次加读锁，保证文件句柄读取的并发安全。
		s.mu.RLock()
		value, err := s.readValueAt(it.ent)
		s.mu.RUnlock()
		if err != nil {
			return err
		}
		if err := fn(KeyValue{Key: []byte(it.key), Value: value}); err != nil {
			return err
		}
	}
	return nil
}

// Len 返回当前有效键的数量。
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.keydir)
}

// Sync 强制将活动文件刷盘。启用 WAL 时，数据落盘后 checkpoint 截断 WAL
// （此时这些记录已安全落在数据文件中，无需再由 WAL 保护）。
func (s *Store) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeFile == nil {
		return nil
	}
	if err := s.activeFile.Sync(); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "刷盘失败")
	}
	if s.wal != nil {
		return s.wal.checkpoint()
	}
	return nil
}

// Checkpoint 将数据文件刷盘并截断 WAL，形成一个恢复检查点。
// 崩溃后从最近 checkpoint 之后的 WAL 记录恢复即可，避免 WAL 无限增长。
func (s *Store) Checkpoint() error {
	return s.Sync()
}

// Close 刷盘并关闭所有打开的文件句柄。
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.activeFile != nil {
		// 关闭前尽力刷盘；此处的刷盘错误不影响关闭流程，仅记录到返回值语义之外。
		_ = s.activeFile.Sync()
	}
	// 优雅关闭：数据已刷盘，checkpoint 截断 WAL，避免下次启动重复重放。
	// （异常终止不会走到这里，WAL 得以保留供崩溃恢复。）
	if s.wal != nil {
		_ = s.wal.checkpoint()
		_ = s.wal.close()
		s.wal = nil
	}
	// 关闭所有读句柄（活动文件也在其中，避免重复关闭）。
	closed := make(map[*os.File]bool)
	for _, f := range s.readers {
		if !closed[f] {
			f.Close()
			closed[f] = true
		}
	}
	s.readers = nil
	s.activeFile = nil
	return nil
}
