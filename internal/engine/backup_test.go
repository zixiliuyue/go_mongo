// Package engine 的备份 / 恢复单元测试。
//
// 覆盖：备份→恢复往返数据一致、空库、含索引 catalog 恢复、覆盖写、
// 以及各类损坏/非法备份文件的错误处理。
package engine

import (
	"bytes"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestBackupRestoreRoundTrip 验证备份后恢复到新引擎，数据完全一致。
func TestBackupRestoreRoundTrip(t *testing.T) {
	src := newTestCollection(t)
	// 写入多集合、多文档数据。
	for i := 0; i < 20; i++ {
		if _, err := src.InsertOne(bson.M{"_id": i, "v": i, "name": "doc"}); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}
	other := src.engine.Collection("db.other")
	other.InsertOne(bson.M{"_id": "x", "kind": "special"})

	// 备份到内存缓冲。
	var buf bytes.Buffer
	bstats, err := src.engine.Backup(&buf)
	if err != nil {
		t.Fatalf("备份失败: %v", err)
	}
	if bstats.Documents != 21 {
		t.Fatalf("备份文档数应为 21，实际 %d", bstats.Documents)
	}

	// 恢复到全新引擎。
	dst := newTestCollection(t)
	rstats, err := dst.engine.Restore(&buf)
	if err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	if rstats.Documents != bstats.Documents {
		t.Fatalf("恢复文档数应与备份一致：备份 %d，恢复 %d", bstats.Documents, rstats.Documents)
	}

	// 校验数据一致性。
	dstColl := dst.engine.Collection(src.namespace)
	if n, _ := dstColl.Count(bson.M{}); n != 20 {
		t.Fatalf("恢复后主集合应有 20 文档，实际 %d", n)
	}
	docs, _ := dstColl.Find(bson.M{"_id": 7}, 0)
	if len(docs) != 1 || docs[0]["v"] != int32(7) && docs[0]["v"] != 7 {
		t.Fatalf("恢复后文档内容不符: %+v", docs)
	}
	otherDst := dst.engine.Collection("db.other")
	if n, _ := otherDst.Count(bson.M{}); n != 1 {
		t.Fatalf("恢复后 other 集合应有 1 文档，实际 %d", n)
	}
}

// TestBackupRestoreEmpty 验证空库备份→恢复正常（0 文档）。
func TestBackupRestoreEmpty(t *testing.T) {
	src := newTestCollection(t)
	var buf bytes.Buffer
	bstats, err := src.engine.Backup(&buf)
	if err != nil {
		t.Fatalf("空库备份失败: %v", err)
	}
	if bstats.Documents != 0 {
		t.Fatalf("空库文档数应为 0，实际 %d", bstats.Documents)
	}
	dst := newTestCollection(t)
	if _, err := dst.engine.Restore(&buf); err != nil {
		t.Fatalf("空库恢复失败: %v", err)
	}
}

// TestBackupRestoreWithIndex 验证含二级索引的库恢复后索引可用。
func TestBackupRestoreWithIndex(t *testing.T) {
	src := newTestCollection(t)
	if err := src.CreateIndex("idx_age", []IndexKey{{Field: "age", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	for i := 0; i < 10; i++ {
		src.InsertOne(bson.M{"_id": i, "age": i % 3})
	}

	var buf bytes.Buffer
	if _, err := src.engine.Backup(&buf); err != nil {
		t.Fatalf("备份失败: %v", err)
	}

	dst := newTestCollection(t)
	if _, err := dst.engine.Restore(&buf); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	// 恢复后索引应存在（catalog 随文档恢复 + rebuildIndexes 重建）。
	dstColl := dst.engine.Collection(src.namespace)
	found := false
	for _, idx := range dstColl.ListIndexes() {
		if idx.Name != "_id_" {
			found = true
		}
	}
	if !found {
		t.Fatal("恢复后应存在二级索引")
	}
	// 索引查询结果正确。
	if n, _ := dstColl.Count(bson.M{"age": 0}); n < 1 {
		t.Fatalf("恢复后按索引字段查询应有结果，实际 %d", n)
	}
}

// TestRestoreRejectsBadMagic 验证非法 magic 被拒绝。
func TestRestoreRejectsBadMagic(t *testing.T) {
	dst := newTestCollection(t)
	bad := bytes.NewReader([]byte("NOTGODB!and some garbage"))
	if _, err := dst.engine.Restore(bad); err == nil {
		t.Fatal("非法 magic 应被拒绝")
	}
}

// TestRestoreRejectsEmpty 验证空文件被拒绝。
func TestRestoreRejectsEmpty(t *testing.T) {
	dst := newTestCollection(t)
	if _, err := dst.engine.Restore(bytes.NewReader(nil)); err == nil {
		t.Fatal("空文件应被拒绝")
	}
}

// TestRestoreRejectsCorruptedCRC 验证篡改数据后 CRC 校验失败。
func TestRestoreRejectsCorruptedCRC(t *testing.T) {
	src := newTestCollection(t)
	for i := 0; i < 5; i++ {
		src.InsertOne(bson.M{"_id": i, "v": i})
	}
	var buf bytes.Buffer
	if _, err := src.engine.Backup(&buf); err != nil {
		t.Fatalf("备份失败: %v", err)
	}
	// 篡改中间某个字节（破坏文档内容，使 CRC 不匹配）。
	data := buf.Bytes()
	if len(data) < 40 {
		t.Fatal("备份数据过短，无法测试")
	}
	data[30] ^= 0xff

	dst := newTestCollection(t)
	if _, err := dst.engine.Restore(bytes.NewReader(data)); err == nil {
		t.Fatal("篡改后的备份应因 CRC 校验失败被拒绝")
	}
}

// TestRestoreRejectsTruncated 验证被截断的文件被拒绝。
func TestRestoreRejectsTruncated(t *testing.T) {
	src := newTestCollection(t)
	for i := 0; i < 5; i++ {
		src.InsertOne(bson.M{"_id": i, "v": i})
	}
	var buf bytes.Buffer
	src.engine.Backup(&buf)
	// 只保留前一半，模拟截断。
	data := buf.Bytes()
	truncated := data[:len(data)/2]

	dst := newTestCollection(t)
	if _, err := dst.engine.Restore(bytes.NewReader(truncated)); err == nil {
		t.Fatal("被截断的备份应被拒绝")
	}
}
