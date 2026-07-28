// Package engine 的命名空间目录能力：枚举与删除集合。
//
// 底层 KV 存储以 "db.coll\x00<_id>" 作为文档 key、以保留前缀存放索引目录。
// 本文件在其上提供“逻辑集合”的枚举与删除，供运维元命令
// （listDatabases / listCollections / dbStats / collStats / drop）使用。
package engine

import (
	"bytes"
	"strings"

	"github.com/gomongo/godb/internal/storage"
)

// NamespaceStat 描述单个命名空间（集合）的统计信息。
type NamespaceStat struct {
	Namespace  string // "db.coll"
	DB         string // 数据库名
	Collection string // 集合名
	Count      int    // 文档数
	Size       int    // 文档 BSON 字节总大小
}

// Namespaces 扫描存储，聚合出所有逻辑集合及其文档数/大小统计。
// 跳过以保留前缀（\x00 开头）存放的索引目录条目。
func (e *Engine) Namespaces() ([]NamespaceStat, error) {
	stats := make(map[string]*NamespaceStat)
	var order []string

	err := e.store.Scan(func(kv storage.KeyValue) error {
		// 索引目录条目以保留前缀开头，跳过。
		if bytes.HasPrefix(kv.Key, catalogPrefix) {
			return nil
		}
		ns, ok := namespaceFromKey(kv.Key)
		if !ok {
			return nil
		}
		st, exists := stats[ns]
		if !exists {
			db, coll := splitNamespace(ns)
			st = &NamespaceStat{Namespace: ns, DB: db, Collection: coll}
			stats[ns] = st
			order = append(order, ns)
		}
		st.Count++
		st.Size += len(kv.Value)
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]NamespaceStat, 0, len(order))
	for _, ns := range order {
		out = append(out, *stats[ns])
	}
	return out, nil
}

// namespaceFromKey 从文档存储 key（"db.coll\x00<id>"）中提取命名空间部分。
func namespaceFromKey(key []byte) (string, bool) {
	i := bytes.IndexByte(key, nsSeparator)
	if i <= 0 {
		return "", false
	}
	return string(key[:i]), true
}

// splitNamespace 将 "db.coll" 拆分为数据库名与集合名（按首个 '.'）。
func splitNamespace(ns string) (db, coll string) {
	if i := strings.IndexByte(ns, '.'); i >= 0 {
		return ns[:i], ns[i+1:]
	}
	return ns, ""
}

// DropCollection 删除指定命名空间下的全部文档及其索引，返回删除的文档数。
func (c *Collection) DropCollection() (int, error) {
	prefix := c.prefix()
	var keys [][]byte
	err := c.engine.store.Scan(func(kv storage.KeyValue) error {
		if bytes.HasPrefix(kv.Key, prefix) {
			k := make([]byte, len(kv.Key))
			copy(k, kv.Key)
			keys = append(keys, k)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, k := range keys {
		if err := c.engine.store.Delete(k); err != nil {
			return 0, err
		}
	}
	// 一并删除该集合上的全部二级索引（含持久化目录）。
	for _, info := range c.ListIndexes() {
		c.DropIndex(info.Name)
	}
	return len(keys), nil
}
