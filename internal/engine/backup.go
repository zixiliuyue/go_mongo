// Package engine 的备份 / 恢复能力。
//
// 背景与动机：
//
//	数据库需要在“不停写”的前提下导出一致的数据快照，并能从快照恢复。底层存储是
//	日志结构 + 内存 keydir，Scan 遍历的是调用时刻的 keydir 快照，天然提供“某一时刻
//	的一致视图”——这正是实现在线备份的基础。本文件在其上提供流式的 Backup / Restore：
//	不将整库物化到内存，而是边扫描边写出、边读入边落盘，支持大数据集。
//
// 备份文件格式（自描述、版本化）：
//
//	Header:  magic(8B "GODBBAK1") | formatVersion(uint32)
//	Records: 重复 [ marker(1B=0x01) | nsLen(uint32) | ns | idLen(uint32) | id | docLen(uint32) | doc ]
//	Footer:  marker(1B=0x00, 记录结束) | docCount(uint64) | crc32(uint32, 覆盖所有记录体)
//
// 说明：用 1 字节 marker 区分“记录/结束”，避免用 nsLen==0 做哨兵——因为索引 catalog
// 条目的 ns 为空（nsLen==0），会与哨兵冲突。仅备份文档与 catalog 的原始 KV；索引在
// Restore 后由 rebuildIndexes 依据 catalog 重建。
package engine

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/storage"
)

// backupMagic 是备份文件的魔数，用于识别文件类型与防止误用。
var backupMagic = []byte("GODBBAK1")

// backupFormatVersion 是备份格式版本，便于未来演进时做兼容处理。
const backupFormatVersion uint32 = 1

// 记录标记：区分“后续为一条记录”与“记录流结束”。
const (
	recordMarker byte = 0x01 // 后跟一条完整记录
	endMarker    byte = 0x00 // 记录流结束，后跟 footer
)

// BackupStats 汇报一次备份/恢复处理的结果。
type BackupStats struct {
	Documents uint64 // 处理的文档数
	Bytes     uint64 // 文档 BSON 字节总量（不含格式开销）
}

// Backup 将当前存储中的全部 KV（文档 + 索引 catalog）以流式方式写入 w，返回统计。
//
// 一致性：基于 store.Scan 的 keydir 快照，导出的是“调用时刻”的一致视图，期间的并发
// 写入不会破坏本次导出的一致性（新写入可能不包含在本次快照中，符合在线备份语义）。
func (e *Engine) Backup(w io.Writer) (BackupStats, error) {
	bw := bufio.NewWriter(w)
	var stats BackupStats

	// 写文件头：magic + 版本。
	if _, err := bw.Write(backupMagic); err != nil {
		return stats, errs.Wrap(err, errs.CodeInternalError, "写入备份头失败")
	}
	if err := binary.Write(bw, binary.LittleEndian, backupFormatVersion); err != nil {
		return stats, errs.Wrap(err, errs.CodeInternalError, "写入备份版本失败")
	}

	crc := crc32.NewIEEE()

	// 逐条写记录：marker(0x01) | nsLen | ns | idLen | id | docLen | doc；同时更新 CRC 与统计。
	err := e.store.Scan(func(kv storage.KeyValue) error {
		ns, docID, ok := splitStoreKey(kv.Key)
		if !ok {
			return nil // 无法解析的 key（异常）跳过，保证备份健壮
		}
		record := encodeBackupRecordRaw(ns, docID, kv.Value)
		crc.Write(record)
		if _, err := bw.Write([]byte{recordMarker}); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "写入备份记录标记失败")
		}
		if _, err := bw.Write(record); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "写入备份记录失败")
		}
		stats.Documents++
		stats.Bytes += uint64(len(kv.Value))
		return nil
	})
	if err != nil {
		return stats, err
	}

	// 写结束哨兵：marker 0x00。
	if _, err := bw.Write([]byte{endMarker}); err != nil {
		return stats, errs.Wrap(err, errs.CodeInternalError, "写入备份结束标记失败")
	}
	// 写 footer：文档数 + CRC。
	if err := binary.Write(bw, binary.LittleEndian, stats.Documents); err != nil {
		return stats, errs.Wrap(err, errs.CodeInternalError, "写入备份文档数失败")
	}
	if err := binary.Write(bw, binary.LittleEndian, crc.Sum32()); err != nil {
		return stats, errs.Wrap(err, errs.CodeInternalError, "写入备份校验和失败")
	}
	if err := bw.Flush(); err != nil {
		return stats, errs.Wrap(err, errs.CodeInternalError, "刷新备份缓冲失败")
	}
	return stats, nil
}

// Restore 从 r 读取备份流并写入存储，恢复完成后重建二级索引，返回统计。
//
// 恢复采用“覆盖写”语义：备份中的每条记录按其原始 key 直接 Put，若目标库已存在同 key
// 会被覆盖。建议恢复到空库以获得干净结果。恢复过程校验 magic/版本/CRC，任一不符即报错，
// 避免用损坏或非法文件污染数据。
func (e *Engine) Restore(r io.Reader) (BackupStats, error) {
	br := bufio.NewReader(r)
	var stats BackupStats

	// 校验文件头。
	head := make([]byte, len(backupMagic))
	if _, err := io.ReadFull(br, head); err != nil {
		return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份头失败（文件为空或损坏）")
	}
	if !bytes.Equal(head, backupMagic) {
		return stats, errs.New(errs.CodeBadValue, "非法的备份文件（magic 不匹配）")
	}
	var version uint32
	if err := binary.Read(br, binary.LittleEndian, &version); err != nil {
		return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份版本失败")
	}
	if version != backupFormatVersion {
		return stats, errs.Newf(errs.CodeBadValue, "不支持的备份版本: %d", version)
	}

	crc := crc32.NewIEEE()
	// 逐条读记录，直到遇到结束哨兵（marker==endMarker）。
	for {
		marker, err := br.ReadByte()
		if err != nil {
			return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份记录标记失败（文件被截断）")
		}
		if marker == endMarker {
			break
		}
		if marker != recordMarker {
			return stats, errs.Newf(errs.CodeBadValue, "非法的备份记录标记: 0x%x", marker)
		}
		var nsLen uint32
		if err := binary.Read(br, binary.LittleEndian, &nsLen); err != nil {
			return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份记录长度失败（文件被截断）")
		}
		ns := make([]byte, nsLen)
		if _, err := io.ReadFull(br, ns); err != nil {
			return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份命名空间失败")
		}
		var idLen uint32
		if err := binary.Read(br, binary.LittleEndian, &idLen); err != nil {
			return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份 _id 长度失败")
		}
		id := make([]byte, idLen)
		if _, err := io.ReadFull(br, id); err != nil {
			return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份 _id 失败")
		}
		var docLen uint32
		if err := binary.Read(br, binary.LittleEndian, &docLen); err != nil {
			return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份文档长度失败")
		}
		doc := make([]byte, docLen)
		if _, err := io.ReadFull(br, doc); err != nil {
			return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份文档失败")
		}

		// 更新 CRC（与写入端相同的记录字节序列）。
		crc.Write(encodeBackupRecordRaw(ns, id, doc))

		// 重建存储 key：
		//   - ns 非空：文档 key = ns + 分隔符 + id；
		//   - ns 为空：保留前缀条目（如索引 catalog），id 即完整 key，直接写回。
		var key []byte
		if len(ns) == 0 {
			key = id
		} else {
			key = make([]byte, 0, len(ns)+1+len(id))
			key = append(key, ns...)
			key = append(key, nsSeparator)
			key = append(key, id...)
		}
		if err := e.store.Put(key, doc); err != nil {
			return stats, err
		}
		stats.Documents++
		stats.Bytes += uint64(len(doc))
	}

	// 读 footer 并校验：文档数 + CRC。
	var wantDocs uint64
	if err := binary.Read(br, binary.LittleEndian, &wantDocs); err != nil {
		return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份文档数失败")
	}
	var wantCRC uint32
	if err := binary.Read(br, binary.LittleEndian, &wantCRC); err != nil {
		return stats, errs.Wrap(err, errs.CodeBadValue, "读取备份校验和失败")
	}
	if wantDocs != stats.Documents {
		return stats, errs.Newf(errs.CodeBadValue,
			"备份文档数不一致：期望 %d，实际 %d", wantDocs, stats.Documents)
	}
	if wantCRC != crc.Sum32() {
		return stats, errs.New(errs.CodeBadValue, "备份校验和不匹配（文件已损坏）")
	}

	// 恢复文档后重建二级索引（catalog 条目已随文档恢复）。
	if err := e.rebuildIndexes(); err != nil {
		return stats, errs.Wrap(err, errs.CodeInternalError, "恢复后重建索引失败")
	}
	return stats, nil
}

// splitStoreKey 将存储 key 拆为 (ns, id)：
//   - 文档 key 形如 "db.coll\x00<id>"，返回 (ns, id, true)；
//   - 索引 catalog 等保留前缀条目：ns 为空、id 为完整 key（原样备份/恢复）。
//
// 为保证 catalog 条目也能完整往返，这里对保留前缀条目用 ns="" + id=完整 key 的形式编码，
// 恢复时 ns 为空则直接以 id 作为完整 key 写回。
func splitStoreKey(key []byte) (ns, id []byte, ok bool) {
	if bytes.HasPrefix(key, catalogPrefix) {
		return nil, key, true // 保留前缀条目：整键作为 id
	}
	i := bytes.IndexByte(key, nsSeparator)
	if i <= 0 || i >= len(key) {
		return nil, nil, false
	}
	return key[:i], key[i+1:], true
}

// encodeBackupRecordRaw 是记录体编码：nsLen|ns|idLen|id|docLen|doc（不含前置 marker）。
func encodeBackupRecordRaw(ns, id, doc []byte) []byte {
	buf := make([]byte, 0, 12+len(ns)+len(id)+len(doc))
	var n [4]byte
	binary.LittleEndian.PutUint32(n[:], uint32(len(ns)))
	buf = append(buf, n[:]...)
	buf = append(buf, ns...)
	binary.LittleEndian.PutUint32(n[:], uint32(len(id)))
	buf = append(buf, n[:]...)
	buf = append(buf, id...)
	binary.LittleEndian.PutUint32(n[:], uint32(len(doc)))
	buf = append(buf, n[:]...)
	buf = append(buf, doc...)
	return buf
}
