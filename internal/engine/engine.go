// Package engine 是数据库引擎层，向上提供类 MongoDB 的集合操作 API，
// 向下组合“磁盘存储引擎（storage）”与“查询匹配引擎（query）”。
//
// 数据组织方式：
//   - 每个文档以 BSON 字节形式存储在底层 KV 存储中；
//   - 存储 key 由“命名空间 + _id”组成，形如 "db.coll\x00<_id 字节>”，
//     从而在单一 KV 空间中隔离不同集合的数据；
//   - 每个文档保证含有 _id 字段，缺失时自动生成 ObjectID。
package engine

import (
	"bytes"
	"time"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/query"
	"github.com/gomongo/godb/internal/storage"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// nsSeparator 分隔命名空间与文档 _id，使用不可见字节避免与正常内容冲突。
const nsSeparator = '\x00'

// Engine 是数据库引擎实例，持有底层存储与指标收集器。
type Engine struct {
	store   *storage.Store
	metrics *metrics.Metrics
}

// New 基于已打开的存储引擎创建数据库引擎。metrics 可为 nil。
func New(store *storage.Store, m *metrics.Metrics) *Engine {
	if m == nil {
		m = metrics.New()
	}
	return &Engine{store: store, metrics: m}
}

// Collection 返回指定命名空间（形如 "db.coll"）的集合句柄。
func (e *Engine) Collection(namespace string) *Collection {
	return &Collection{engine: e, namespace: namespace}
}

// Metrics 返回引擎的指标收集器，便于外部读取快照。
func (e *Engine) Metrics() *metrics.Metrics {
	return e.metrics
}

// Collection 表示单个集合，提供 CRUD 操作。
type Collection struct {
	engine    *Engine
	namespace string
}

// docKey 根据文档 _id 构造底层存储 key：namespace + 分隔符 + id 字节。
func (c *Collection) docKey(id []byte) []byte {
	buf := make([]byte, 0, len(c.namespace)+1+len(id))
	buf = append(buf, c.namespace...)
	buf = append(buf, nsSeparator)
	buf = append(buf, id...)
	return buf
}

// prefix 返回该集合所有文档 key 的公共前缀，用于扫描时过滤。
func (c *Collection) prefix() []byte {
	buf := make([]byte, 0, len(c.namespace)+1)
	buf = append(buf, c.namespace...)
	buf = append(buf, nsSeparator)
	return buf
}

// idBytes 将文档的 _id 值编码为可作为存储 key 的字节序列。
// ObjectID 直接用其 12 字节；其他类型（字符串/数字等）用 BSON 编码保证唯一可比。
func idBytes(id any) ([]byte, error) {
	if oid, ok := id.(primitive.ObjectID); ok {
		b := make([]byte, 12)
		copy(b, oid[:])
		return b, nil
	}
	// 用一个单字段文档编码，确保不同类型的 _id 不会产生歧义。
	raw, err := bson.Marshal(bson.M{"_id": id})
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeBadValue, "无法编码 _id")
	}
	return raw, nil
}

// ensureID 确保文档含有 _id：若缺失则生成新的 ObjectID 并写回文档。
// 返回文档的 _id 值。
func ensureID(doc bson.M) any {
	if id, ok := doc["_id"]; ok && id != nil {
		return id
	}
	oid := primitive.NewObjectID()
	doc["_id"] = oid
	return oid
}

// InsertOne 插入单个文档。若无 _id 则自动生成，返回文档 _id。
// 若 _id 已存在则返回 CodeDuplicateKey。
func (c *Collection) InsertOne(doc bson.M) (any, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpInsert)

	id := ensureID(doc)
	idb, err := idBytes(id)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	key := c.docKey(idb)

	// 唯一键校验：key 已存在则冲突。
	if _, gerr := c.engine.store.Get(key); gerr == nil {
		c.engine.metrics.IncError()
		return nil, errs.New(errs.CodeDuplicateKey, "存在重复的 _id")
	}

	raw, err := bson.Marshal(doc)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, errs.Wrap(err, errs.CodeBadValue, "文档序列化失败")
	}
	if err := c.engine.store.Put(key, raw); err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	return id, nil
}

// InsertMany 批量插入文档，返回所有插入文档的 _id 列表。
// 任一文档失败即返回错误（已插入的不回滚，与简单实现语义一致）。
func (c *Collection) InsertMany(docs []bson.M) ([]any, error) {
	ids := make([]any, 0, len(docs))
	for _, doc := range docs {
		id, err := c.InsertOne(doc)
		if err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// scanMatching 遍历集合内所有文档，返回满足匹配器的文档及其存储 key。
// 该方法是 Find/Update/Delete 的公共基础。
func (c *Collection) scanMatching(matcher *query.Matcher, limit int) ([]bson.M, [][]byte, error) {
	prefix := c.prefix()
	var docs []bson.M
	var keys [][]byte

	err := c.engine.store.Scan(func(kv storage.KeyValue) error {
		// 仅处理属于当前集合的 key。
		if !bytes.HasPrefix(kv.Key, prefix) {
			return nil
		}
		var doc bson.M
		if err := bson.Unmarshal(kv.Value, &doc); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "文档反序列化失败")
		}
		if matcher.Match(doc) {
			docs = append(docs, doc)
			// 复制 key，避免底层缓冲被复用导致数据错乱。
			k := make([]byte, len(kv.Key))
			copy(k, kv.Key)
			keys = append(keys, k)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// limit>0 时截断结果集。
	if limit > 0 && len(docs) > limit {
		docs = docs[:limit]
		keys = keys[:limit]
	}
	return docs, keys, nil
}

// compileFilter 将 bson.M 过滤条件编译为查询匹配器。
func compileFilter(filter bson.M) (*query.Matcher, error) {
	m := make(map[string]any, len(filter))
	for k, v := range filter {
		m[k] = v
	}
	return query.Compile(m)
}

// asBSONM 将各种文档表示（bson.M / bson.D / map）统一转换为 bson.M。
// 由于 OP_MSG 解码得到的嵌套文档是 bson.D，此处需一并兼容。
func asBSONM(v any) (bson.M, bool) {
	switch d := v.(type) {
	case bson.M:
		return d, true
	case map[string]any:
		return bson.M(d), true
	case bson.D:
		m := make(bson.M, len(d))
		for _, e := range d {
			m[e.Key] = e.Value
		}
		return m, true
	default:
		return nil, false
	}
}
