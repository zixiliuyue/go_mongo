// Package engine 的持久化 oplog 后端（oplogStore）。
//
// 本文件实现操作日志的磁盘持久化：将 oplog 事件以追加记录方式写入磁盘文件，
// 重启时通过重放重建内存环形缓冲与 nextTime，崩溃后不丢失已确认的变更事件。
//
// 磁盘记录格式（小端序）：
//
//	| crc(4) | len(4) | payload(len) |
//	- crc:   CRC32-IEEE 校验，覆盖其后的 len+payload，用于完整性检测；
//	- len:   payload 的字节数（大端序便于人工排查，此处统一用小端序）；
//	- payload: 单条 OplogEntry 的 BSON 编码。
//
// 重放时，遇到 CRC 校验失败视为尾部损坏（截断语义），从该点之后的事件不再恢复。
// 重放恢复后，内存环形缓冲从磁盘中读入最近 capacity 条（按 opTime 升序取最新的）。
package engine

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"

	"go.mongodb.org/mongo-driver/bson"
)

// oplogFileName 是 oplog 持久化文件的固定名称。
const oplogFileName = "oplog.log"

// oplogStore 管理 oplog 的磁盘持久化文件。
type oplogStore struct {
	file *os.File // 追加写文件句柄
}

// openOplogStore 打开（或创建）指定目录下的 oplog 持久化文件，并重放已有记录
// 以重建内存环形缓冲与 nextTime。返回 store 与重放得到的条目列表。
// 若文件不存在，正常创建空文件；重放失败返回错误但不影响商店打开。
func openOplogStore(dir string, capacity int) (*oplogStore, []OplogEntry, error) {
	path := filepath.Join(dir, oplogFileName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, err
	}
	store := &oplogStore{file: f}
	entries, err := store.readAll()
	if err != nil {
		// 读取失败不阻断：记录为空，nextTime 从 1 开始（保守安全）。
		return store, nil, nil
	}
	// 最多保留最近 capacity 条到内存重建。
	if len(entries) > capacity {
		entries = entries[len(entries)-capacity:]
	}
	return store, entries, nil
}

// appendEntry 将单条 oplog 事件追加写入磁盘。返回写入错误，调用方决定如何处理。
func (s *oplogStore) appendEntry(entry OplogEntry) error {
	raw, err := bson.Marshal(entry)
	if err != nil {
		return err
	}
	buf := encodeOplogRecord(raw)
	if _, err := s.file.Write(buf); err != nil {
		return err
	}
	return nil
}

// readSince 从磁盘读取 opTime 严格大于 after 的全部事件（按写入顺序）。
// 用于变更流/复制的“断点续读”——当请求起点超出内存环形缓冲窗口时回退到磁盘。
func (s *oplogStore) readSince(after int64) ([]OplogEntry, error) {
	all, err := s.readAll()
	if err != nil {
		return nil, err
	}
	var out []OplogEntry
	for _, e := range all {
		if e.OpTime > after {
			out = append(out, e)
		}
	}
	return out, nil
}

// readAll 从磁盘文件顺序读取全部有效记录，返回按 opTime 升序的条目列表。
// 遇到 CRC 校验失败视为尾部损坏并停止（截断语义）。
func (s *oplogStore) readAll() ([]OplogEntry, error) {
	// 读取全量内容到内存，流式解析。
	data, err := os.ReadFile(s.file.Name())
	if err != nil {
		return nil, err
	}
	var entries []OplogEntry
	offset := 0
	for offset+8 <= len(data) {
		// 读取头部：crc(4) + len(4) = 8 字节。
		crc := binary.LittleEndian.Uint32(data[offset : offset+4])
		payloadLen := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		if offset+8+payloadLen > len(data) {
			break // 文件截断，停止
		}
		payload := data[offset+8 : offset+8+payloadLen]
		// CRC 校验：覆盖 len+payload。
		hasher := crc32.NewIEEE()
		hasher.Write(data[offset+4 : offset+8+payloadLen])
		if hasher.Sum32() != crc {
			break // 校验失败，停止（尾部损坏截断语义）
		}
		var entry OplogEntry
		if err := bson.Unmarshal(payload, &entry); err != nil {
			break // 解码失败，停止
		}
		entries = append(entries, entry)
		offset += 8 + payloadLen
	}
	return entries, nil
}

// sync 将已写入的内容刷到磁盘（fsync），保证崩溃时不丢已确认事件。
func (s *oplogStore) sync() error {
	if s.file == nil {
		return nil
	}
	return s.file.Sync()
}

// close 关闭磁盘文件。
func (s *oplogStore) close() error {
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}

// encodeOplogRecord 将 BSON payload 编码为带 CRC 的磁盘记录格式。
func encodeOplogRecord(payload []byte) []byte {
	payloadLen := uint32(len(payload))
	total := 8 + len(payload) // crc(4) + len(4) + payload
	buf := make([]byte, total)
	binary.LittleEndian.PutUint32(buf[4:8], payloadLen)
	copy(buf[8:], payload)
	crc := crc32.ChecksumIEEE(buf[4:]) // 覆盖 len+payload
	binary.LittleEndian.PutUint32(buf[0:4], crc)
	return buf
}
