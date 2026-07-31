// Package engine 的 _id 主键直取快路径（IDHACK）优化。
//
// 背景与动机：
//
//	底层存储对主键（namespace + _id 编码）本就维护 O(1) 的哈希索引（keydir），
//	store.Get(docKey) 即可直接命中单条文档。但引擎层的查询/更新/删除此前统一走
//	scanMatchingFilter：由于二级索引从不为 _id 建索引，selectPlan 返回 planNone，
//	于是形如 {_id: x} 的最常见等值查询退化为整表扫描（O(n) + 全量 bson.Unmarshal）。
//
//	本文件提供 IDHACK 快路径：识别“仅按单个标量 _id 等值”的过滤条件，直接用
//	store.Get 定位单条文档，把 FindOne/UpdateOne/DeleteOne({_id}) 从 O(n) 降为 O(1)。
//
// 适用与回退：
//   - 仅当过滤条件恰为 {"_id": <标量>}（无其它字段、无操作符文档、无 $ 前缀键）时启用；
//   - _id 为操作符文档（如 {$in:[...]}、{$gt:...}）、或还有其它过滤字段时，不适用，
//     交由原有索引选择/全表扫描路径处理，保证语义完全不变；
//   - 命中快路径后仍用 matcher 复核一次，保持与扫描路径一致的匹配语义（防御性）。
package engine

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/query"
)

// idFastPathKey 判断过滤条件是否可走 _id 主键直取快路径。
//
// 返回 (存储 key, true) 表示可走快路径；否则返回 (nil, false)。
// 条件：过滤条件有且仅有 "_id" 一个键，且其值为标量（非操作符文档）。
func (c *Collection) idFastPathKey(filter bson.M) ([]byte, bool) {
	if len(filter) != 1 {
		return nil, false
	}
	idVal, ok := filter["_id"]
	if !ok {
		return nil, false
	}
	// _id 值若是操作符文档（{$in}/{$gt} 等），不适用等值直取。
	if _, isOpDoc := operatorDoc(idVal); isOpDoc {
		return nil, false
	}
	// 某些实现中 _id 可能是普通嵌套文档；idBytes 能编码即可作为等值主键。
	idb, err := idBytes(idVal)
	if err != nil {
		return nil, false
	}
	return c.docKey(idb), true
}

// getByIDKey 按主键直接读取单条文档并用 matcher 复核。
//
// 返回：
//   - 命中且通过复核：([]bson.M{doc}, [][]byte{key}, true, nil)
//   - 主键不存在或复核不通过：(nil, nil, true, nil)（found=true 表示已走快路径，无需回退扫描）
//   - 反序列化等异常：(nil, nil, true, err)
//
// found 用于让调用方区分“快路径已处理”（无论是否有结果）与“不适用快路径”。
func (c *Collection) getByIDKey(key []byte, matcher *query.Matcher) ([]bson.M, [][]byte, error) {
	raw, err := c.engine.store.Get(key)
	if err != nil {
		// 主键不存在：等值查询结果为空（非错误）。
		return nil, nil, nil
	}
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	// 复核：与扫描路径保持一致的匹配语义。
	if matcher != nil && !matcher.Match(doc) {
		return nil, nil, nil
	}
	// 复制 key，避免调用方持有可能被复用的底层缓冲。
	k := make([]byte, len(key))
	copy(k, key)
	return []bson.M{doc}, [][]byte{k}, nil
}
