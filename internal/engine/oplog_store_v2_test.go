// Package engine 的 oplog v2 持久化后端单元测试。
//
// 测试框架：Go 标准库 testing。用例覆盖标准场景、边界与错误场景：
//   - 记录/文件头编解码与格式常量正确性；
//   - 重启恢复（重放 + nextTime 续接 + 索引重建）；
//   - 稀疏索引断点定位（超出内存窗口的断点续读）；
//   - 崩溃场景：记录尾部半写、payload 位翻转、记录魔数破坏、文件头损坏的截断/重置；
//   - fsync 三种策略（always/interval/none）的落盘行为；
//   - 关闭幂等与后台刷盘协程的启停。
package engine

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// openV2 是测试辅助：在 dir 打开 v2 存储并返回后端与重放条目。
func openV2(t *testing.T, dir string, capacity int, opts oplogV2Options) (*oplogStoreV2, []OplogEntry) {
	t.Helper()
	s, entries, err := openOplogStoreV2(dir, capacity, opts)
	if err != nil {
		t.Fatalf("打开 v2 存储失败: %v", err)
	}
	return s, entries
}

// mkEntry 构造一条测试用 oplog 事件。
func mkEntry(op int64) OplogEntry {
	return OplogEntry{OpTime: op, Op: opInsert, Namespace: "d.c", DocKey: bson.M{"_id": op}, Doc: bson.M{"_id": op, "v": op}}
}

// TestV2RecordCodec 验证记录编码格式与字段布局正确（标准场景）。
func TestV2RecordCodec(t *testing.T) {
	payload := []byte("hello-payload")
	rec := encodeOplogV2Record(42, payload)

	if len(rec) != oplogV2RecHeaderSize+len(payload)+oplogV2RecTrailerSize {
		t.Fatalf("记录长度不符: %d", len(rec))
	}
	if string(rec[0:4]) != oplogV2RecMagic {
		t.Fatal("记录魔数错误")
	}
	if int64(binary.LittleEndian.Uint64(rec[4:12])) != 42 {
		t.Fatal("opTime 编码错误")
	}
	if int(binary.LittleEndian.Uint32(rec[12:16])) != len(payload) {
		t.Fatal("payloadLen 编码错误")
	}
	// 头部 CRC 覆盖前 16 字节。
	if binary.LittleEndian.Uint32(rec[16:20]) != crc32.ChecksumIEEE(rec[0:16]) {
		t.Fatal("头部 CRC 错误")
	}
	// 数据体 CRC 覆盖 payload。
	if binary.LittleEndian.Uint32(rec[20+len(payload):]) != crc32.ChecksumIEEE(payload) {
		t.Fatal("数据体 CRC 错误")
	}
}

// TestV2AppendAndRestart 验证追加后重启能恢复全部事件并续接 opTime（标准场景）。
func TestV2AppendAndRestart(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()

	s1, entries := openV2(t, dir, 100, opts)
	if len(entries) != 0 {
		t.Fatalf("新文件应无历史事件，实际 %d", len(entries))
	}
	for i := int64(1); i <= 5; i++ {
		if err := s1.appendEntry(mkEntry(i)); err != nil {
			t.Fatalf("追加失败: %v", err)
		}
	}
	if s1.lastOpTime != 5 {
		t.Fatalf("lastOpTime 应为 5，实际 %d", s1.lastOpTime)
	}
	if err := s1.close(); err != nil {
		t.Fatalf("关闭失败: %v", err)
	}

	// 重启：重新打开应重放 5 条并可续写。
	s2, entries2 := openV2(t, dir, 100, opts)
	defer s2.close()
	if len(entries2) != 5 {
		t.Fatalf("重启应恢复 5 条，实际 %d", len(entries2))
	}
	if entries2[4].OpTime != 5 || entries2[0].OpTime != 1 {
		t.Fatalf("恢复顺序异常: %+v", entries2)
	}
	if s2.lastOpTime != 5 {
		t.Fatalf("重启后 lastOpTime 应为 5，实际 %d", s2.lastOpTime)
	}
}

// TestV2ReadSinceWithIndex 验证稀疏索引断点定位与 readSince 的正确性（边界场景）。
func TestV2ReadSinceWithIndex(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	opts.indexInterval = 4 // 小间隔，制造多个锚点
	s, _ := openV2(t, dir, 1000, opts)
	defer s.close()

	for i := int64(1); i <= 20; i++ {
		s.appendEntry(mkEntry(i))
	}
	// 应产生若干索引锚点（每 4 条一个）。
	if len(s.index) < 5 {
		t.Fatalf("应有至少 5 个索引锚点，实际 %d", len(s.index))
	}

	// readSince(0) 应返回全部 20 条。
	all, err := s.readSince(0)
	if err != nil || len(all) != 20 {
		t.Fatalf("readSince(0) 应返回 20 条，实际 %d err=%v", len(all), err)
	}
	// readSince(15) 应返回 16..20 共 5 条。
	tail, err := s.readSince(15)
	if err != nil || len(tail) != 5 || tail[0].OpTime != 16 {
		t.Fatalf("readSince(15) 应返回 16..20，实际 %+v err=%v", tail, err)
	}
	// readSince(20) 应为空。
	empty, _ := s.readSince(20)
	if len(empty) != 0 {
		t.Fatalf("readSince(20) 应为空，实际 %d", len(empty))
	}
}

// TestV2TailHalfWriteTruncated 验证尾部半写记录被截断（崩溃场景）。
func TestV2TailHalfWriteTruncated(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	s, _ := openV2(t, dir, 100, opts)
	s.appendEntry(mkEntry(1))
	s.appendEntry(mkEntry(2))
	s.close()

	// 向文件尾部追加半条记录（仅记录魔数 + 部分头），模拟崩溃半写。
	path := filepath.Join(dir, oplogV2FileName)
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	f.Write([]byte(oplogV2RecMagic))  // 记录魔数
	f.Write([]byte{0x01, 0x02, 0x03}) // 不足的头部字节
	f.Close()

	// 重开：半写尾部应被截断，仅恢复 2 条。
	s2, entries := openV2(t, dir, 100, opts)
	defer s2.close()
	if len(entries) != 2 {
		t.Fatalf("半写截断后应恢复 2 条，实际 %d", len(entries))
	}
}

// TestV2PayloadBitFlipTruncated 验证 payload 位翻转（数据体 CRC 失配）触发截断（崩溃场景）。
func TestV2PayloadBitFlipTruncated(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	s, _ := openV2(t, dir, 100, opts)
	s.appendEntry(mkEntry(1))
	s.appendEntry(mkEntry(2))
	writeOff := s.writeOffset
	s.close()

	// 翻转第二条记录 payload 中的某个字节（在第一条记录之后的区域）。
	path := filepath.Join(dir, oplogV2FileName)
	data, _ := os.ReadFile(path)
	// 破坏靠近文件末尾的一个 payload 字节（在 trailer 之前）。
	flipPos := int(writeOff) - oplogV2RecTrailerSize - 1
	data[flipPos] ^= 0xFF
	os.WriteFile(path, data, 0o644)

	// 重开：第二条 payloadCRC 失配被截断，仅第一条有效。
	s2, entries := openV2(t, dir, 100, opts)
	defer s2.close()
	if len(entries) != 1 || entries[0].OpTime != 1 {
		t.Fatalf("payload 损坏后应仅恢复第 1 条，实际 %+v", entries)
	}
}

// TestV2RecordMagicCorruptTruncated 验证记录魔数被破坏时截断（崩溃场景）。
func TestV2RecordMagicCorruptTruncated(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	s, _ := openV2(t, dir, 100, opts)
	s.appendEntry(mkEntry(1))
	s.close()

	// 破坏第一条记录的魔数（位于文件头之后）。
	path := filepath.Join(dir, oplogV2FileName)
	data, _ := os.ReadFile(path)
	data[oplogV2HeaderSize] ^= 0xFF
	os.WriteFile(path, data, 0o644)

	s2, entries := openV2(t, dir, 100, opts)
	defer s2.close()
	if len(entries) != 0 {
		t.Fatalf("记录魔数损坏应无有效记录，实际 %d", len(entries))
	}
}

// TestV2HeaderCorruptResets 验证文件头损坏时重置为空文件（崩溃场景）。
func TestV2HeaderCorruptResets(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	s, _ := openV2(t, dir, 100, opts)
	s.appendEntry(mkEntry(1))
	s.close()

	// 破坏文件头魔数。
	path := filepath.Join(dir, oplogV2FileName)
	data, _ := os.ReadFile(path)
	data[0] ^= 0xFF
	os.WriteFile(path, data, 0o644)

	// 重开：头损坏 → 重置为空，之后可正常写入。
	s2, entries := openV2(t, dir, 100, opts)
	defer s2.close()
	if len(entries) != 0 {
		t.Fatalf("头损坏应重置为空，实际 %d", len(entries))
	}
	if err := s2.appendEntry(mkEntry(7)); err != nil {
		t.Fatalf("重置后应可写入: %v", err)
	}
	got, _ := s2.readSince(0)
	if len(got) != 1 || got[0].OpTime != 7 {
		t.Fatalf("重置后写入应可读回，实际 %+v", got)
	}
}

// TestV2SyncAlways 验证 syncAlways 策略每次写入立即落盘（可靠性场景）。
func TestV2SyncAlways(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	opts.policy = syncAlways
	s, _ := openV2(t, dir, 100, opts)
	defer s.close()

	if err := s.appendEntry(mkEntry(1)); err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	// syncAlways 下写完即已落盘，dirty 应为 false。
	s.mu.Lock()
	dirty := s.dirty
	s.mu.Unlock()
	if dirty {
		t.Fatal("syncAlways 写入后 dirty 应为 false")
	}
}

// TestV2SyncNone 验证 syncNone 策略不主动 fsync（性能场景），显式 sync 仍可用。
func TestV2SyncNone(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	opts.policy = syncNone
	s, _ := openV2(t, dir, 100, opts)
	defer s.close()

	s.appendEntry(mkEntry(1))
	// syncNone 下不主动刷盘，dirty 应为 true。
	s.mu.Lock()
	dirty := s.dirty
	s.mu.Unlock()
	if !dirty {
		t.Fatal("syncNone 写入后 dirty 应为 true")
	}
	// 显式 sync 后 dirty 清除。
	if err := s.sync(); err != nil {
		t.Fatalf("显式 sync 失败: %v", err)
	}
	s.mu.Lock()
	dirty = s.dirty
	s.mu.Unlock()
	if dirty {
		t.Fatal("显式 sync 后 dirty 应为 false")
	}
}

// TestV2SyncIntervalBackground 验证 syncInterval 后台刷盘协程会自动清除 dirty（性能与可靠平衡）。
func TestV2SyncIntervalBackground(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	opts.policy = syncInterval
	opts.syncEvery = 20 * time.Millisecond
	s, _ := openV2(t, dir, 100, opts)
	defer s.close()

	s.appendEntry(mkEntry(1))
	// 等待后台刷盘协程运行至少一个周期。
	deadline := time.Now().Add(time.Second)
	cleared := false
	for time.Now().Before(deadline) {
		s.mu.Lock()
		d := s.dirty
		s.mu.Unlock()
		if !d {
			cleared = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !cleared {
		t.Fatal("后台刷盘应在周期内清除 dirty")
	}
}

// TestV2CloseIdempotent 验证 close 幂等。
func TestV2CloseIdempotent(t *testing.T) {
	dir := t.TempDir()
	s, _ := openV2(t, dir, 100, defaultOplogV2Options())
	if err := s.close(); err != nil {
		t.Fatalf("首次关闭失败: %v", err)
	}
	if err := s.close(); err != nil {
		t.Fatalf("重复关闭应安全: %v", err)
	}
}

// TestV2EngineIntegrationRestart 验证经引擎 API 启用 v2 持久化后的重启恢复（端到端）。
func TestV2EngineIntegrationRestart(t *testing.T) {
	dir := t.TempDir()

	eng1 := newCSTestEngine(t)
	if err := eng1.EnableOplogPersistent(dir, 100); err != nil {
		t.Fatalf("启用 v2 持久化失败: %v", err)
	}
	c := eng1.Collection("test.c")
	c.InsertOne(bson.M{"_id": 1})
	c.InsertOne(bson.M{"_id": 2})
	c.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": 9}})
	if eng1.OplogLastOpTime() != 3 {
		t.Fatalf("关闭前 lastOpTime 应为 3，实际 %d", eng1.OplogLastOpTime())
	}
	eng1.CloseOplog()

	// 重启引擎，重放 v2 文件。
	eng2 := newCSTestEngine(t)
	if err := eng2.EnableOplogPersistent(dir, 100); err != nil {
		t.Fatalf("重启启用失败: %v", err)
	}
	defer eng2.CloseOplog()
	events := eng2.OplogSince(0)
	if len(events) != 3 {
		t.Fatalf("重启后应重放 3 条，实际 %d", len(events))
	}
	// 新写入应从 opTime=4 续接。
	eng2.Collection("test.c").InsertOne(bson.M{"_id": 3})
	if eng2.OplogLastOpTime() != 4 {
		t.Fatalf("重启后新事件应续接为 4，实际 %d", eng2.OplogLastOpTime())
	}
}

// TestV2OptionDefaults 验证非法/零值选项被归一化为默认值（边界场景）。
func TestV2OptionDefaults(t *testing.T) {
	dir := t.TempDir()
	// indexInterval<=0 与 syncEvery<=0 应被归一化。
	s, _, err := openOplogStoreV2(dir, 100, oplogV2Options{policy: syncNone, indexInterval: 0, syncEvery: 0})
	if err != nil {
		t.Fatalf("打开失败: %v", err)
	}
	defer s.close()
	if s.opts.indexInterval != defaultIndexInterval {
		t.Fatalf("indexInterval 应归一化为默认值，实际 %d", s.opts.indexInterval)
	}
	if s.opts.syncEvery <= 0 {
		t.Fatal("syncEvery 应归一化为正值")
	}
}

// TestV2CapacityTrimOnRestart 验证重启时按 capacity 裁剪返回给内存的条目（边界场景）。
func TestV2CapacityTrimOnRestart(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	s, _ := openV2(t, dir, 1000, opts)
	for i := int64(1); i <= 10; i++ {
		s.appendEntry(mkEntry(i))
	}
	s.close()

	// 以 capacity=3 重开：仅返回最近 3 条给内存（磁盘仍保留全量）。
	s2, entries := openV2(t, dir, 3, opts)
	defer s2.close()
	if len(entries) != 3 || entries[0].OpTime != 8 || entries[2].OpTime != 10 {
		t.Fatalf("capacity 裁剪应返回最近 3 条(8..10)，实际 %+v", entries)
	}
	// 磁盘仍可读回全量。
	all, _ := s2.readSince(0)
	if len(all) != 10 {
		t.Fatalf("磁盘应保留全量 10 条，实际 %d", len(all))
	}
}

// TestV2VersionMismatchResets 验证版本号不匹配时重置为空（错误场景）。
func TestV2VersionMismatchResets(t *testing.T) {
	dir := t.TempDir()
	opts := defaultOplogV2Options()
	s, _ := openV2(t, dir, 100, opts)
	s.appendEntry(mkEntry(1))
	s.close()

	// 篡改文件头版本号为一个不支持的值，并同步更新头部 CRC 使其"看似合法"，
	// 从而精确触发"版本不匹配"分支（而非头部 CRC 失败分支）。
	path := filepath.Join(dir, oplogV2FileName)
	data, _ := os.ReadFile(path)
	binary.LittleEndian.PutUint16(data[4:6], 999)                              // 改版本
	binary.LittleEndian.PutUint32(data[24:28], crc32.ChecksumIEEE(data[0:24])) // 重算头 CRC
	os.WriteFile(path, data, 0o644)

	s2, entries := openV2(t, dir, 100, opts)
	defer s2.close()
	if len(entries) != 0 {
		t.Fatalf("版本不匹配应重置为空，实际 %d", len(entries))
	}
}

// TestV2ReadSinceEmptyStore 验证空存储 readSince 返回空（边界场景）。
func TestV2ReadSinceEmptyStore(t *testing.T) {
	dir := t.TempDir()
	s, _ := openV2(t, dir, 100, defaultOplogV2Options())
	defer s.close()
	got, err := s.readSince(0)
	if err != nil || len(got) != 0 {
		t.Fatalf("空存储 readSince 应返回空，实际 %d err=%v", len(got), err)
	}
}

// TestV2SyncNoDirty 验证无脏数据时 sync 直接返回（边界场景）。
func TestV2SyncNoDirty(t *testing.T) {
	dir := t.TempDir()
	s, _ := openV2(t, dir, 100, defaultOplogV2Options())
	defer s.close()
	// 未写入任何数据，dirty=false，sync 应无副作用返回 nil。
	if err := s.sync(); err != nil {
		t.Fatalf("无脏数据 sync 应返回 nil: %v", err)
	}
}
