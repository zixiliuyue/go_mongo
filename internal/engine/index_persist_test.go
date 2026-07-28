// Package engine 的二级索引持久化（index catalog persistence）单元测试。
//
// 覆盖内容：
//   - 创建索引后重启（重新打开存储 + 新建引擎），索引目录恢复且等值查询仍命中
//   - 重启后新插入的文档也能进入恢复的索引
//   - drop 索引后重启不再恢复
//   - 索引目录条目不污染集合扫描 / 文档查询
//   - catalog key 与文档 key 的前缀隔离
//   - store 为 nil 时的纯内存降级（持久化静默跳过）
package engine

import (
	"bytes"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// openEngineAt 在指定目录打开存储并创建引擎，返回引擎与关闭函数，供“重启”测试复用。
func openEngineAt(t *testing.T, dir string) (*Engine, func()) {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	eng := New(store, nil)
	return eng, func() { store.Close() }
}

// TestIndexPersistAcrossRestart 验证创建索引后重启，索引恢复且等值查询命中。
func TestIndexPersistAcrossRestart(t *testing.T) {
	dir := t.TempDir()

	// 第一阶段：建索引 + 写数据，然后关闭（模拟进程退出）。
	eng1, close1 := openEngineAt(t, dir)
	c1 := eng1.Collection("test.users")
	if err := c1.CreateIndex("city_1", []IndexKey{{Field: "city", Order: 1}}); err != nil {
		t.Fatalf("创建索引失败: %v", err)
	}
	c1.InsertOne(bson.M{"_id": 1, "city": "北京"})
	c1.InsertOne(bson.M{"_id": 2, "city": "上海"})
	c1.InsertOne(bson.M{"_id": 3, "city": "北京"})
	close1()

	// 第二阶段：重新打开（模拟重启），索引应自动恢复。
	eng2, close2 := openEngineAt(t, dir)
	defer close2()
	c2 := eng2.Collection("test.users")

	// 索引目录应恢复。
	infos := c2.ListIndexes()
	if len(infos) != 1 || infos[0].Name != "city_1" {
		t.Fatalf("重启后应恢复 city_1 索引: %+v", infos)
	}

	// 等值查询仍应命中，返回 2 条北京文档。
	docs, err := c2.Find(bson.M{"city": "北京"}, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(docs) != 2 {
		t.Errorf("重启后索引查询应命中 2 条, 实际 %d", len(docs))
	}
}

// TestIndexPersistBackfillsExistingDocs 验证重启后回填了重启前写入的全部文档。
func TestIndexPersistBackfillsExistingDocs(t *testing.T) {
	dir := t.TempDir()

	eng1, close1 := openEngineAt(t, dir)
	c1 := eng1.Collection("test.c")
	// 先写数据，再建索引（触发回填），再写更多数据。
	c1.InsertOne(bson.M{"_id": 1, "k": "a"})
	c1.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c1.InsertOne(bson.M{"_id": 2, "k": "a"})
	close1()

	eng2, close2 := openEngineAt(t, dir)
	defer close2()
	c2 := eng2.Collection("test.c")
	docs, _ := c2.Find(bson.M{"k": "a"}, 0)
	if len(docs) != 2 {
		t.Errorf("重启后应回填全部 2 条 k=a 文档, 实际 %d", len(docs))
	}
}

// TestIndexPersistNewInsertAfterRestart 验证重启后新插入文档进入恢复的索引。
func TestIndexPersistNewInsertAfterRestart(t *testing.T) {
	dir := t.TempDir()

	eng1, close1 := openEngineAt(t, dir)
	eng1.Collection("test.c").CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	close1()

	eng2, close2 := openEngineAt(t, dir)
	defer close2()
	c2 := eng2.Collection("test.c")
	c2.InsertOne(bson.M{"_id": 1, "k": "x"})

	docs, _ := c2.Find(bson.M{"k": "x"}, 0)
	if len(docs) != 1 {
		t.Errorf("重启后新插入文档应进入索引, 实际命中 %d", len(docs))
	}
}

// TestIndexDropNotRestoredAfterRestart 验证 drop 索引后重启不再恢复。
func TestIndexDropNotRestoredAfterRestart(t *testing.T) {
	dir := t.TempDir()

	eng1, close1 := openEngineAt(t, dir)
	c1 := eng1.Collection("test.c")
	c1.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c1.CreateIndex("m_1", []IndexKey{{Field: "m", Order: 1}})
	if !c1.DropIndex("k_1") {
		t.Fatal("删除索引应成功")
	}
	close1()

	eng2, close2 := openEngineAt(t, dir)
	defer close2()
	infos := eng2.Collection("test.c").ListIndexes()
	if len(infos) != 1 || infos[0].Name != "m_1" {
		t.Errorf("重启后仅应恢复未删除的 m_1: %+v", infos)
	}
}

// TestCatalogDoesNotPolluteQueries 验证索引目录条目不会出现在文档查询结果中。
func TestCatalogDoesNotPolluteQueries(t *testing.T) {
	c := newTestCollection(t) // 命名空间 testdb.users
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "k": "v"})

	// 全表查询应只返回真实文档，不含 catalog 条目。
	docs, _ := c.Find(bson.M{}, 0)
	if len(docs) != 1 {
		t.Errorf("查询不应包含索引目录条目, 实际返回 %d 条", len(docs))
	}
	if _, isCatalog := docs[0]["ns"]; isCatalog {
		if _, hasKeys := docs[0]["keys"]; hasKeys {
			t.Errorf("查询结果疑似混入 catalog 条目: %+v", docs[0])
		}
	}
	// Count 同样不应把 catalog 计入。
	if n, _ := c.Count(bson.M{}); n != 1 {
		t.Errorf("Count 不应包含 catalog 条目, 实际 %d", n)
	}
}

// TestCatalogKeyPrefixIsolation 验证 catalog key 与文档 key 前缀空间隔离。
func TestCatalogKeyPrefixIsolation(t *testing.T) {
	ck := catalogKey("test.users", "k_1")
	if !bytes.HasPrefix(ck, catalogPrefix) {
		t.Error("catalog key 应带保留前缀")
	}
	// 文档 key 形如 "test.users\x00...", 不应带 catalog 前缀。
	docPrefix := []byte("test.users\x00")
	if bytes.HasPrefix(docPrefix, catalogPrefix) {
		t.Error("文档 key 前缀不应与 catalog 前缀重叠")
	}
	if bytes.HasPrefix(ck, docPrefix) {
		t.Error("catalog key 不应落入某集合的文档前缀空间")
	}
}

// TestCatalogEncodeDecodeRoundTrip 验证 catalog 条目编解码往返一致。
func TestCatalogEncodeDecodeRoundTrip(t *testing.T) {
	in := catalogEntry{
		NS:   "db.coll",
		Name: "a_1_b_-1",
		Keys: []IndexKey{{Field: "a", Order: 1}, {Field: "b", Order: -1}},
	}
	raw, err := encodeCatalogEntry(in)
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	out, err := decodeCatalogEntry(raw)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if out.NS != in.NS || out.Name != in.Name || len(out.Keys) != 2 {
		t.Fatalf("往返不一致: %+v", out)
	}
	if out.Keys[0].Field != "a" || out.Keys[0].Order != 1 ||
		out.Keys[1].Field != "b" || out.Keys[1].Order != -1 {
		t.Errorf("字段定义往返不一致: %+v", out.Keys)
	}
}

// TestPersistNilStoreNoop 验证 store 为 nil 时持久化相关函数静默降级。
func TestPersistNilStoreNoop(t *testing.T) {
	if err := persistCatalog(nil, catalogEntry{NS: "a.b", Name: "x"}); err != nil {
		t.Errorf("nil store 持久化应静默成功: %v", err)
	}
	if err := deleteCatalog(nil, "a.b", "x"); err != nil {
		t.Errorf("nil store 删除应静默成功: %v", err)
	}
	entries, err := loadCatalogEntries(nil)
	if err != nil || entries != nil {
		t.Errorf("nil store 加载应返回空: entries=%v err=%v", entries, err)
	}
}
