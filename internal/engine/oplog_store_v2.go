// Package engine 的 oplog v2 持久化后端（oplogStoreV2）。
//
// 相较 v1（单文件追加 + 每记录单 CRC + 每次全量扫描），v2 面向中等规模业务场景
// 重新设计了磁盘存储格式，在“性能 / 可靠性 / 可恢复性”之间取得平衡：
//
// # 一、存储布局（自上而下）
//
//	+----------------------------+
//	| 文件头 File Header (32B)    |  魔数/版本/baseOpTime/创建时间/头部CRC
//	+----------------------------+
//	| 记录 Record 1              |  自描述记录（见下）
//	| 记录 Record 2              |
//	| ...                        |
//	+----------------------------+
//
// # 二、文件头（固定 32 字节，小端序）
//
//	| magic(4)="OPL2" | version(2) | reserved(2) | baseOpTime(8) | createUnixNano(8) | headerCRC(4) | pad(4) |
//	- magic:       文件魔数，用于识别格式并与 v1（无头）区分；
//	- version:     格式版本号，便于未来演进；
//	- baseOpTime:  该文件首条记录的 opTime（元信息，便于快速判断文件覆盖范围）；
//	- headerCRC:   头部 CRC32（覆盖前 24 字节），开机先校验头部完整性。
//
// # 三、记录格式（自描述，小端序）
//
//	| recMagic(4)="OREC" | opTime(8) | payloadLen(4) | headerCRC(4) | payload(payloadLen) | payloadCRC(4) |
//	- recMagic:   记录魔数（数据冗余），损坏后可用于重新对齐/识别记录边界；
//	- opTime:     记录自带操作序号，支撑稀疏索引与断点定位（无需解码 payload）；
//	- headerCRC:  记录头 CRC32（覆盖 recMagic+opTime+payloadLen），先校验头再读 payload；
//	- payload:    单条 OplogEntry 的 BSON 编码；
//	- payloadCRC: 数据体 CRC32（双重校验），检测 payload 位翻转/半写。
//
// # 四、稀疏索引与断点定位
//
//	内存维护稀疏索引（每 indexInterval 条记录一个锚点 {opTime, offset}）。readSince
//	通过二分在锚点中定位不大于 after 的最近锚点，从该偏移开始顺读，避免每次全量扫描，
//	使断点续读接近 O(log N + 命中区间) 而非 O(N)。
//
// # 五、可靠性与性能平衡
//
//   - 双 CRC + 记录魔数：提供数据冗余与错误校验，崩溃/半写时能精确定位损坏点并截断；
//   - fsync 策略：syncAlways（每次落盘，最可靠）/ syncInterval（后台定时刷盘，默认，
//     兼顾吞吐）/ syncNone（交由 OS，最快）。默认 syncInterval 使高频写入不被每次
//     fsync 拖慢，同时把“丢失窗口”限制在一个刷盘周期内。
//
// # 六、恢复流程（开机 / 崩溃回溯）
//
//  1. 校验文件头魔数/版本/头部CRC；头损坏则视为需重建；
//  2. 从头顺扫每条记录：校验记录魔数 → 头CRC → payloadCRC → BSON 解码；
//  3. 任一步失败即视为“尾部损坏”，在该点截断（丢弃其后不可信数据），保证一致性；
//  4. 重建稀疏索引与 lastOpTime、写偏移。
package engine

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// ---- 格式常量 ----

const (
	oplogV2FileName = "oplog.v2.log" // v2 持久化文件名
	oplogV2Magic    = "OPL2"         // 文件头魔数
	oplogV2RecMagic = "OREC"         // 记录魔数
	oplogV2Version  = uint16(2)      // 格式版本

	oplogV2HeaderSize = 32 // 文件头固定字节数
	// 记录头字节数：recMagic(4)+opTime(8)+payloadLen(4)+headerCRC(4) = 20。
	oplogV2RecHeaderSize = 20
	// 记录尾部 payloadCRC 字节数。
	oplogV2RecTrailerSize = 4

	// defaultIndexInterval 是稀疏索引锚点间隔（每 N 条记录记一个偏移锚点）。
	defaultIndexInterval = 64
)

// syncPolicy 定义 fsync 刷盘策略。
type syncPolicy int

const (
	// syncInterval 后台定时刷盘（默认）：兼顾吞吐，丢失窗口 <= 一个刷盘周期。
	syncInterval syncPolicy = iota
	// syncAlways 每次写入后立即 fsync：最可靠，吞吐最低。
	syncAlways
	// syncNone 不主动 fsync，交由操作系统：最快，可靠性最低。
	syncNone
)

// oplogV2Options 是 v2 存储的可选配置。
type oplogV2Options struct {
	policy        syncPolicy    // fsync 策略
	syncEvery     time.Duration // syncInterval 模式下的后台刷盘周期
	indexInterval int           // 稀疏索引锚点间隔
}

// defaultOplogV2Options 返回默认配置：后台定时刷盘、每 200ms、索引间隔 64。
func defaultOplogV2Options() oplogV2Options {
	return oplogV2Options{
		policy:        syncInterval,
		syncEvery:     200 * time.Millisecond,
		indexInterval: defaultIndexInterval,
	}
}

// indexAnchor 是稀疏索引中的一个锚点，记录某条记录的 opTime 及其在文件中的字节偏移。
type indexAnchor struct {
	opTime int64 // 记录的操作序号
	offset int64 // 记录在文件中的起始偏移
}

// oplogStoreV2 是 oplog 的 v2 磁盘持久化后端，实现 oplogPersister 接口。
type oplogStoreV2 struct {
	mu   sync.Mutex
	file *os.File
	path string
	opts oplogV2Options

	writeOffset int64         // 下一条记录的写入偏移（文件当前有效末尾）
	recordCount int           // 已写入的有效记录数（用于决定何时记录索引锚点）
	index       []indexAnchor // 稀疏索引（按 opTime/offset 升序）
	baseOpTime  int64         // 文件首条记录的 opTime（写入首条时确定）
	lastOpTime  int64         // 最新记录的 opTime

	dirty  bool          // 距上次 fsync 是否有未刷盘写入
	stopCh chan struct{} // 后台刷盘协程停止信号
	wg     sync.WaitGroup
}

// openOplogStoreV2 打开（或创建）v2 持久化文件并完成恢复，返回后端与重放条目。
// capacity 用于裁剪返回给内存环形缓冲的条目数量（磁盘保留全量）。
func openOplogStoreV2(dir string, capacity int, opts oplogV2Options) (*oplogStoreV2, []OplogEntry, error) {
	if opts.indexInterval <= 0 {
		opts.indexInterval = defaultIndexInterval
	}
	if opts.syncEvery <= 0 {
		opts.syncEvery = 200 * time.Millisecond
	}
	path := filepath.Join(dir, oplogV2FileName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, nil, err
	}
	s := &oplogStoreV2{file: f, path: path, opts: opts, stopCh: make(chan struct{})}

	// 执行恢复：校验/写入文件头、顺扫记录、重建索引，返回全部有效条目。
	entries, err := s.recover()
	if err != nil {
		f.Close()
		return nil, nil, err
	}

	// 启动后台刷盘协程（仅 syncInterval 模式）。
	if s.opts.policy == syncInterval {
		s.wg.Add(1)
		go s.backgroundSync()
	}

	// 裁剪为最近 capacity 条返回给内存环形缓冲。
	if capacity > 0 && len(entries) > capacity {
		entries = entries[len(entries)-capacity:]
	}
	return s, entries, nil
}

// recover 执行文件恢复：处理文件头，顺扫全部记录并做完整性校验，重建索引与元信息。
// 返回按 opTime 升序的全部有效条目。遇损坏尾部时截断文件到最后一条有效记录之后。
func (s *oplogStoreV2) recover() ([]OplogEntry, error) {
	info, err := s.file.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()

	// 空文件：写入全新文件头，初始化偏移。
	if size == 0 {
		if err := s.writeHeader(0); err != nil {
			return nil, err
		}
		s.writeOffset = oplogV2HeaderSize
		return nil, nil
	}

	// 读取全部内容用于顺序解析（中等规模场景可一次载入）。
	data := make([]byte, size)
	if _, err := s.file.ReadAt(data, 0); err != nil {
		return nil, err
	}

	// 校验文件头；头损坏或过小则视为文件不可信，重置为全新空文件。
	if !s.validHeader(data) {
		return s.resetToEmpty()
	}
	s.baseOpTime = int64(binary.LittleEndian.Uint64(data[8:16]))

	// 顺扫记录，逐条完整性校验；遇损坏即在该点截断。
	entries, validEnd := s.scanRecords(data)

	// 若存在损坏尾部（validEnd < size），截断文件丢弃不可信数据。
	if validEnd < size {
		if err := s.file.Truncate(validEnd); err != nil {
			return nil, err
		}
	}
	s.writeOffset = validEnd
	return entries, nil
}

// scanRecords 从文件头之后顺序解析记录，返回有效条目与最后一条有效记录的结束偏移。
// 同时重建稀疏索引与 lastOpTime。遇任何完整性问题即停止（截断语义）。
func (s *oplogStoreV2) scanRecords(data []byte) ([]OplogEntry, int64) {
	var entries []OplogEntry
	offset := int64(oplogV2HeaderSize)
	total := int64(len(data))

	for offset+oplogV2RecHeaderSize+oplogV2RecTrailerSize <= total {
		start := offset
		// 记录魔数校验（数据冗余）。
		if string(data[offset:offset+4]) != oplogV2RecMagic {
			break
		}
		payloadLen := int64(binary.LittleEndian.Uint32(data[offset+12 : offset+16]))
		headerCRC := binary.LittleEndian.Uint32(data[offset+16 : offset+20])
		// 记录头 CRC 校验（覆盖 recMagic+opTime+payloadLen，其中含 opTime 字节）。
		if crc32.ChecksumIEEE(data[offset:offset+16]) != headerCRC {
			break
		}
		// 边界检查：payload + trailer 是否完整。
		payloadStart := offset + oplogV2RecHeaderSize
		payloadEnd := payloadStart + payloadLen
		if payloadEnd+oplogV2RecTrailerSize > total {
			break // 尾部半写，截断
		}
		payload := data[payloadStart:payloadEnd]
		payloadCRC := binary.LittleEndian.Uint32(data[payloadEnd : payloadEnd+oplogV2RecTrailerSize])
		// 数据体 CRC 校验（双重校验）。
		if crc32.ChecksumIEEE(payload) != payloadCRC {
			break
		}
		// BSON 解码。
		var entry OplogEntry
		if err := bson.Unmarshal(payload, &entry); err != nil {
			break
		}

		entries = append(entries, entry)
		if len(entries) == 1 {
			s.baseOpTime = entry.OpTime
		}
		s.lastOpTime = entry.OpTime
		s.recordCount++
		// 按间隔记录稀疏索引锚点（首条也记）。
		if (s.recordCount-1)%s.opts.indexInterval == 0 {
			s.index = append(s.index, indexAnchor{opTime: entry.OpTime, offset: start})
		}
		offset = payloadEnd + oplogV2RecTrailerSize
	}
	return entries, offset
}

// appendEntry 将单条事件按 v2 格式追加写入，并按策略刷盘、维护索引。实现 oplogPersister。
func (s *oplogStoreV2) appendEntry(entry OplogEntry) error {
	raw, err := bson.Marshal(entry)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rec := encodeOplogV2Record(entry.OpTime, raw)
	if _, err := s.file.WriteAt(rec, s.writeOffset); err != nil {
		return err
	}
	start := s.writeOffset
	s.writeOffset += int64(len(rec))
	if s.recordCount == 0 {
		s.baseOpTime = entry.OpTime
	}
	s.recordCount++
	s.lastOpTime = entry.OpTime
	// 维护稀疏索引锚点。
	if (s.recordCount-1)%s.opts.indexInterval == 0 {
		s.index = append(s.index, indexAnchor{opTime: entry.OpTime, offset: start})
	}
	s.dirty = true

	// syncAlways：立即落盘。
	if s.opts.policy == syncAlways {
		if err := s.file.Sync(); err != nil {
			return err
		}
		s.dirty = false
	}
	return nil
}

// readSince 返回 opTime 严格大于 after 的全部事件，利用稀疏索引二分定位起始偏移，
// 从该偏移顺读并解码，避免每次全量扫描。实现 oplogPersister。
func (s *oplogStoreV2) readSince(after int64) ([]OplogEntry, error) {
	s.mu.Lock()
	startOffset := s.locateOffset(after)
	end := s.writeOffset
	s.mu.Unlock()

	if startOffset >= end {
		return nil, nil
	}
	// 读取 [startOffset, end) 区间并解码。
	buf := make([]byte, end-startOffset)
	if _, err := s.file.ReadAt(buf, startOffset); err != nil {
		return nil, err
	}
	var out []OplogEntry
	offset := int64(0)
	total := int64(len(buf))
	for offset+oplogV2RecHeaderSize+oplogV2RecTrailerSize <= total {
		if string(buf[offset:offset+4]) != oplogV2RecMagic {
			break
		}
		opTime := int64(binary.LittleEndian.Uint64(buf[offset+4 : offset+12]))
		payloadLen := int64(binary.LittleEndian.Uint32(buf[offset+12 : offset+16]))
		payloadStart := offset + oplogV2RecHeaderSize
		payloadEnd := payloadStart + payloadLen
		if payloadEnd+oplogV2RecTrailerSize > total {
			break
		}
		if opTime > after {
			var entry OplogEntry
			if err := bson.Unmarshal(buf[payloadStart:payloadEnd], &entry); err != nil {
				break
			}
			out = append(out, entry)
		}
		offset = payloadEnd + oplogV2RecTrailerSize
	}
	return out, nil
}

// locateOffset 用稀疏索引二分查找 opTime<=after 的最近锚点偏移，作为顺读起点。
// 无合适锚点时从文件头之后开始。调用方需持有 s.mu。
func (s *oplogStoreV2) locateOffset(after int64) int64 {
	if len(s.index) == 0 {
		return oplogV2HeaderSize
	}
	// 二分：找到最后一个 opTime <= after 的锚点。
	lo, hi := 0, len(s.index)-1
	best := int64(oplogV2HeaderSize)
	for lo <= hi {
		mid := (lo + hi) / 2
		if s.index[mid].opTime <= after {
			best = s.index[mid].offset
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best
}

// sync 将缓冲写入刷到磁盘（fsync）。实现 oplogPersister。
func (s *oplogStoreV2) sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil || !s.dirty {
		return nil
	}
	if err := s.file.Sync(); err != nil {
		return err
	}
	s.dirty = false
	return nil
}

// close 停止后台刷盘协程、执行最后一次刷盘并关闭文件。实现 oplogPersister。
func (s *oplogStoreV2) close() error {
	s.mu.Lock()
	if s.file == nil {
		s.mu.Unlock()
		return nil
	}
	stopCh := s.stopCh
	s.mu.Unlock()

	// 停止后台刷盘协程（若有）。
	if s.opts.policy == syncInterval && stopCh != nil {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
		s.wg.Wait()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty {
		_ = s.file.Sync()
		s.dirty = false
	}
	err := s.file.Close()
	s.file = nil
	return err
}

// backgroundSync 是 syncInterval 模式的后台刷盘协程，周期性 fsync 有变更的数据。
func (s *oplogStoreV2) backgroundSync() {
	defer s.wg.Done()
	ticker := time.NewTicker(s.opts.syncEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			_ = s.sync()
		}
	}
}

// ---- 文件头与记录编码辅助 ----

// writeHeader 在文件起始写入 v2 文件头。调用方保证文件为空或允许覆盖头部。
func (s *oplogStoreV2) writeHeader(baseOpTime int64) error {
	buf := make([]byte, oplogV2HeaderSize)
	copy(buf[0:4], oplogV2Magic)
	binary.LittleEndian.PutUint16(buf[4:6], oplogV2Version)
	// buf[6:8] reserved = 0
	binary.LittleEndian.PutUint64(buf[8:16], uint64(baseOpTime))
	binary.LittleEndian.PutUint64(buf[16:24], uint64(time.Now().UnixNano()))
	binary.LittleEndian.PutUint32(buf[24:28], crc32.ChecksumIEEE(buf[0:24]))
	// buf[28:32] pad = 0
	if _, err := s.file.WriteAt(buf, 0); err != nil {
		return err
	}
	return s.file.Sync()
}

// validHeader 校验文件头魔数、版本与头部 CRC。
func (s *oplogStoreV2) validHeader(data []byte) bool {
	if len(data) < oplogV2HeaderSize {
		return false
	}
	if string(data[0:4]) != oplogV2Magic {
		return false
	}
	if binary.LittleEndian.Uint16(data[4:6]) != oplogV2Version {
		return false
	}
	want := binary.LittleEndian.Uint32(data[24:28])
	return crc32.ChecksumIEEE(data[0:24]) == want
}

// resetToEmpty 将文件重置为仅含全新文件头的空状态（用于头损坏/不可信时）。
func (s *oplogStoreV2) resetToEmpty() ([]OplogEntry, error) {
	if err := s.file.Truncate(0); err != nil {
		return nil, err
	}
	if err := s.writeHeader(0); err != nil {
		return nil, err
	}
	s.writeOffset = oplogV2HeaderSize
	s.recordCount = 0
	s.index = nil
	s.baseOpTime = 0
	s.lastOpTime = 0
	return nil, nil
}

// encodeOplogV2Record 将一条事件编码为 v2 记录字节：
// recMagic + opTime + payloadLen + headerCRC + payload + payloadCRC。
func encodeOplogV2Record(opTime int64, payload []byte) []byte {
	total := oplogV2RecHeaderSize + len(payload) + oplogV2RecTrailerSize
	buf := make([]byte, total)
	copy(buf[0:4], oplogV2RecMagic)
	binary.LittleEndian.PutUint64(buf[4:12], uint64(opTime))
	binary.LittleEndian.PutUint32(buf[12:16], uint32(len(payload)))
	binary.LittleEndian.PutUint32(buf[16:20], crc32.ChecksumIEEE(buf[0:16])) // 头部 CRC
	copy(buf[20:20+len(payload)], payload)
	binary.LittleEndian.PutUint32(buf[20+len(payload):], crc32.ChecksumIEEE(payload)) // 数据体 CRC
	return buf
}
