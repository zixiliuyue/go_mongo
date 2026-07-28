// Package storage 的预写日志（WAL, Write-Ahead Log）实现。
//
// 背景与价值：本存储引擎的数据文件本身即追加写日志，Open 时通过 CRC 重放恢复。
// 但当 syncOnWrite=false 时，数据文件的 Write 仅落入操作系统页缓存，进程崩溃
// （或掉电）可能丢失最近若干条“已向客户端确认”的写入。WAL 在此基础上提供更强的
// 崩溃恢复保证：
//
//	写路径先把变更追加到 WAL（可按 writeConcern 决定是否 fsync），再写数据文件；
//	崩溃重启时，先重放数据文件，再重放 WAL——WAL 中“数据文件未落盘”的记录得以补齐；
//	当数据文件被显式刷盘后，执行 checkpoint 截断 WAL（这些记录已在数据文件中持久化）。
//
// WAL 记录格式（小端序）：
//
//	| crc(4) | lsn(8) | opType(1) | keySize(4) | valueSize(4) | key | value |
//
// crc 覆盖 crc 字段之后的全部内容，用于检测半写/损坏；opType 0=put,1=delete。
package storage

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"

	"github.com/gomongo/godb/internal/errs"
)

// WAL 记录头部布局（定长 21 字节）。
const (
	walHeaderSize        = 21
	walCRCOff            = 0
	walLSNOff            = 4
	walOpOff             = 12
	walKeySizeOff        = 13
	walValueSizeOff      = 17
	walOpPut        byte = 0
	walOpDelete     byte = 1
)

// walFileName 是 WAL 段文件名。
const walFileName = "wal.log"

// walEntry 是从 WAL 解码出的单条记录。
type walEntry struct {
	lsn       uint64 // 日志序列号（单调递增）
	tombstone bool   // 是否为删除
	key       []byte
	value     []byte
}

// WAL 管理单个预写日志段文件。并发安全由所属 Store 的写锁保证（WAL 仅在持写锁时被写）。
type WAL struct {
	path    string
	file    *os.File
	nextLSN uint64 // 下一条记录使用的 LSN
}

// openWAL 打开（或创建）指定目录下的 WAL 段，以追加模式写入。
func openWAL(dir string) (*WAL, error) {
	path := filepath.Join(dir, walFileName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "打开 WAL 段失败")
	}
	return &WAL{path: path, file: f}, nil
}

// append 追加一条记录到 WAL，返回分配的 LSN。调用方需持有 Store 写锁。
func (w *WAL) append(tombstone bool, key, value []byte) (uint64, error) {
	lsn := w.nextLSN
	w.nextLSN++

	total := walHeaderSize + len(key) + len(value)
	buf := make([]byte, total)
	binary.LittleEndian.PutUint64(buf[walLSNOff:], lsn)
	if tombstone {
		buf[walOpOff] = walOpDelete
	} else {
		buf[walOpOff] = walOpPut
	}
	binary.LittleEndian.PutUint32(buf[walKeySizeOff:], uint32(len(key)))
	binary.LittleEndian.PutUint32(buf[walValueSizeOff:], uint32(len(value)))
	copy(buf[walHeaderSize:], key)
	copy(buf[walHeaderSize+len(key):], value)

	// CRC 覆盖 crc 字段之后的全部内容。
	crc := crc32.ChecksumIEEE(buf[walLSNOff:])
	binary.LittleEndian.PutUint32(buf[walCRCOff:], crc)

	if _, err := w.file.Write(buf); err != nil {
		return 0, errs.Wrap(err, errs.CodeInternalError, "写入 WAL 记录失败")
	}
	return lsn, nil
}

// sync 将 WAL 落盘。用于 writeConcern{j:true} 或 checkpoint 前的持久化保证。
func (w *WAL) sync() error {
	if err := w.file.Sync(); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "WAL 刷盘失败")
	}
	return nil
}

// replay 顺序读取 WAL 全部有效记录。遇到 CRC 校验失败视为尾部损坏并停止（截断语义）。
func (w *WAL) replay() ([]walEntry, error) {
	f, err := os.Open(w.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errs.Wrap(err, errs.CodeInternalError, "打开 WAL 段读取失败")
	}
	defer f.Close()

	// entries 数量在重放前未知（流式读取），初始容量给一个经验值以减少扩容。
	entries := make([]walEntry, 0, 16)
	var offset int64
	head := make([]byte, walHeaderSize)
	for {
		n, rerr := f.ReadAt(head, offset)
		if n < walHeaderSize || rerr != nil {
			break
		}
		crc := binary.LittleEndian.Uint32(head[walCRCOff:])
		lsn := binary.LittleEndian.Uint64(head[walLSNOff:])
		op := head[walOpOff]
		keySize := binary.LittleEndian.Uint32(head[walKeySizeOff:])
		valueSize := binary.LittleEndian.Uint32(head[walValueSizeOff:])

		key := make([]byte, keySize)
		value := make([]byte, valueSize)
		if _, err := f.ReadAt(key, offset+walHeaderSize); err != nil {
			break
		}
		if valueSize > 0 {
			if _, err := f.ReadAt(value, offset+walHeaderSize+int64(keySize)); err != nil {
				break
			}
		}
		// CRC 校验：失败认为尾部损坏，停止重放。
		hasher := crc32.NewIEEE()
		hasher.Write(head[walLSNOff:])
		hasher.Write(key)
		hasher.Write(value)
		if hasher.Sum32() != crc {
			break
		}

		entries = append(entries, walEntry{lsn: lsn, tombstone: op == walOpDelete, key: key, value: value})
		offset += int64(walHeaderSize) + int64(keySize) + int64(valueSize)
		if lsn >= w.nextLSN {
			w.nextLSN = lsn + 1
		}
	}
	return entries, nil
}

// checkpoint 截断 WAL 段（清空内容）。调用前应确保数据文件已持久化，
// 因为截断后这些记录将无法从 WAL 恢复——它们此时应已安全落在数据文件中。
func (w *WAL) checkpoint() error {
	if err := w.file.Truncate(0); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "截断 WAL 失败")
	}
	if _, err := w.file.Seek(0, 0); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "重置 WAL 写偏移失败")
	}
	if err := w.file.Sync(); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "checkpoint 刷盘失败")
	}
	return nil
}

// close 关闭 WAL 段文件。
func (w *WAL) close() error {
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}
