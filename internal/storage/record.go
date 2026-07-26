// Package storage 实现基于日志结构（log-structured）的磁盘存储引擎。
//
// 采用类 Bitcask 的设计：
//   - 所有写入以追加（append-only）方式写入数据文件，天然顺序写、吞吐高；
//   - 内存中维护 keydir 索引，记录每个 key 最新记录的位置（文件 + 偏移）；
//   - 删除通过写入“墓碑（tombstone）”记录实现；
//   - 通过 compaction 合并旧文件、回收被覆盖/删除记录占用的空间。
//
// 本文件定义磁盘记录的二进制格式与编解码。
package storage

import (
	"encoding/binary"
	"hash/crc32"

	"github.com/gomongo/godb/internal/errs"
)

// 记录头部布局（定长 21 字节），采用小端序：
//
//	| crc(4) | tombstone(1) | timestamp(8) | keySize(4) | valueSize(4) |
//
// 头部之后依次是 key 与 value 的原始字节。
const (
	headerSize   = 21 // 记录头部固定长度
	crcOffset    = 0
	tombstoneOff = 4
	timestampOff = 5
	keySizeOff   = 13
	valueSizeOff = 17
)

// record 表示一条内存中的记录，用于编码写盘或从盘解码得到。
type record struct {
	tombstone bool   // 是否为删除墓碑
	timestamp int64  // 写入时间戳（纳秒），用于冲突时判断新旧
	key       []byte // 键的原始字节
	value     []byte // 值的原始字节（墓碑时为空）
}

// encode 将记录序列化为字节切片。头部的 CRC 覆盖“头部剩余字段 + key + value”，
// 用于读取时校验数据完整性，防止半写/磁盘损坏导致的脏数据。
func (r *record) encode() []byte {
	keySize := len(r.key)
	valueSize := len(r.value)
	total := headerSize + keySize + valueSize
	buf := make([]byte, total)

	// 填充头部（CRC 稍后回填）。
	if r.tombstone {
		buf[tombstoneOff] = 1
	}
	binary.LittleEndian.PutUint64(buf[timestampOff:], uint64(r.timestamp))
	binary.LittleEndian.PutUint32(buf[keySizeOff:], uint32(keySize))
	binary.LittleEndian.PutUint32(buf[valueSizeOff:], uint32(valueSize))

	// 填充 key 与 value。
	copy(buf[headerSize:], r.key)
	copy(buf[headerSize+keySize:], r.value)

	// 计算并回填 CRC，覆盖除 CRC 字段以外的全部内容。
	crc := crc32.ChecksumIEEE(buf[tombstoneOff:])
	binary.LittleEndian.PutUint32(buf[crcOffset:], crc)
	return buf
}

// decodeHeader 从头部字节解析出各字段。返回 key/value 长度供上层读取后续数据。
func decodeHeader(head []byte) (crc uint32, tombstone bool, timestamp int64, keySize, valueSize uint32) {
	crc = binary.LittleEndian.Uint32(head[crcOffset:])
	tombstone = head[tombstoneOff] == 1
	timestamp = int64(binary.LittleEndian.Uint64(head[timestampOff:]))
	keySize = binary.LittleEndian.Uint32(head[keySizeOff:])
	valueSize = binary.LittleEndian.Uint32(head[valueSizeOff:])
	return
}

// verifyCRC 根据头部剩余字段与 key/value 重算 CRC，与记录中的 CRC 比对。
func verifyCRC(head, key, value []byte, expected uint32) error {
	hasher := crc32.NewIEEE()
	hasher.Write(head[tombstoneOff:]) // 头部去掉 CRC 字段的部分
	hasher.Write(key)
	hasher.Write(value)
	if hasher.Sum32() != expected {
		return errs.New(errs.CodeInternalError, "记录 CRC 校验失败，数据可能已损坏")
	}
	return nil
}
