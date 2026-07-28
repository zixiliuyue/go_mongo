// Package engine 的二级索引持久化（index catalog persistence）。
//
// 设计取舍：二级索引的倒排桶（bucket）完全由文档内容派生，无需持久化桶本身；
// 只需持久化“索引目录（catalog）”——即每个索引的命名空间、名称与字段定义。
// 进程重启时读取 catalog，再遍历对应集合的文档回填桶，即可完整重建索引。
//
// 存储方式：复用底层 KV 存储，将 catalog 条目写在一个保留前缀下。
// 保留前缀以不可见字节 \x00 开头，而文档存储 key 形如 "db.coll\x00<id>"（以库名
// 首字符这类可见字节开头），二者前缀空间天然隔离，互不干扰：
//   - 集合扫描按 "db.coll\x00" 前缀过滤，不会命中 catalog 条目；
//   - catalog 加载按保留前缀过滤，不会命中文档。
package engine

import (
	"bytes"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/storage"
)

// catalogPrefix 是索引 catalog 条目的保留 key 前缀。
// 以 \x00 开头，确保与任何 "db.coll\x00..." 文档 key 的前缀空间隔离。
var catalogPrefix = []byte("\x00__godb_index_catalog__\x00")

// catalogEntry 是持久化到存储中的单条索引目录记录。
type catalogEntry struct {
	NS          string     `bson:"ns"`          // 命名空间 "db.coll"
	Name        string     `bson:"name"`        // 索引名
	Keys        []IndexKey `bson:"keys"`        // 索引字段定义（有序）
	ExpireAfter int        `bson:"expireAfter"` // TTL 过期秒数（0 表示非 TTL）
}

// catalogKey 构造某个索引在 catalog 中的存储 key：前缀 + ns + \x00 + name。
// ns 与 name 之间以 \x00 分隔，避免不同 (ns,name) 拼接产生歧义。
func catalogKey(ns, name string) []byte {
	buf := make([]byte, 0, len(catalogPrefix)+len(ns)+1+len(name))
	buf = append(buf, catalogPrefix...)
	buf = append(buf, ns...)
	buf = append(buf, nsSeparator)
	buf = append(buf, name...)
	return buf
}

// encodeCatalogEntry 将 catalog 条目编码为 BSON 字节。
func encodeCatalogEntry(e catalogEntry) ([]byte, error) {
	raw, err := bson.Marshal(e)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "索引目录编码失败")
	}
	return raw, nil
}

// decodeCatalogEntry 将 BSON 字节解码为 catalog 条目。
func decodeCatalogEntry(raw []byte) (catalogEntry, error) {
	var e catalogEntry
	if err := bson.Unmarshal(raw, &e); err != nil {
		return catalogEntry{}, errs.Wrap(err, errs.CodeInternalError, "索引目录解码失败")
	}
	return e, nil
}

// persistCatalog 将一条索引目录写入存储。store 为 nil 时静默跳过（便于无持久化的测试注入）。
func persistCatalog(store Store, e catalogEntry) error {
	if store == nil {
		return nil
	}
	raw, err := encodeCatalogEntry(e)
	if err != nil {
		return err
	}
	if err := store.Put(catalogKey(e.NS, e.Name), raw); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "索引目录持久化失败")
	}
	return nil
}

// deleteCatalog 从存储中删除一条索引目录。store 为 nil 时静默跳过。
func deleteCatalog(store Store, ns, name string) error {
	if store == nil {
		return nil
	}
	if err := store.Delete(catalogKey(ns, name)); err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "索引目录删除失败")
	}
	return nil
}

// loadCatalogEntries 扫描存储，读取全部索引目录条目。store 为 nil 时返回空。
func loadCatalogEntries(store Store) ([]catalogEntry, error) {
	if store == nil {
		return nil, nil
	}
	var entries []catalogEntry
	err := store.Scan(func(kv storage.KeyValue) error {
		if !bytes.HasPrefix(kv.Key, catalogPrefix) {
			return nil
		}
		e, derr := decodeCatalogEntry(kv.Value)
		if derr != nil {
			return derr
		}
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}
