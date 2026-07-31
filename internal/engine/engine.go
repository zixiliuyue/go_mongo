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
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/query"
	"github.com/gomongo/godb/internal/storage"
)

// nsSeparator 分隔命名空间与文档 _id，使用不可见字节避免与正常内容冲突。
const nsSeparator = '\x00'

// Store 抽象了引擎层对底层存储的最小依赖。
//
// 通过依赖倒置（面向接口而非具体实现），引擎层不再耦合具体的存储引擎，
// 从而：
//   - 便于单元测试注入内存 mock，无需真实磁盘；
//   - 便于未来替换存储实现（如 LSM-Tree、内存引擎）而不改动引擎层；
//   - 明确了层间契约，符合“单向依赖、依赖抽象”的分层原则。
//
// 该接口由 storage.Store 实现。
type Store interface {
	// Get 根据 key 读取最新的 value；key 不存在时返回错误。
	Get(key []byte) ([]byte, error)
	// Put 写入一个键值对。
	Put(key, value []byte) error
	// Delete 删除一个键（幂等）。
	Delete(key []byte) error
	// Scan 遍历所有有效键值对，对每一项调用 fn；fn 返回 error 时中止遍历。
	Scan(fn func(kv storage.KeyValue) error) error
	// Sync 强制刷盘（含 WAL checkpoint），用于 writeConcern{j:true} 的持久化保证。
	Sync() error
}

// Engine 是数据库引擎实例，持有底层存储与指标收集器。
type Engine struct {
	store       Store
	metrics     *metrics.Metrics
	indexes     *indexManager
	oplog       *oplog     // 内存操作日志；nil 表示未启用（变更流/复制依赖它）
	logger      Logger     // 结构化日志；nil 时为无操作（见 SetLogger）
	planCache   *PlanCache // 查询计划编译缓存；nil 表示不启用
	docCache    *DocCache  // 文档解码缓存；nil 表示不启用（仅用于只读匹配路径）
	maxDocBytes int32      // 单文档最大字节数（写入校验）；<=0 表示不限制

	// role 是节点的复制角色（primary/secondary），以原子方式读写。
	// 默认 0 = RolePrimary，保持单机既有“可写”行为。
	role int32

	// writeMu 用于将“读-改-写”复合操作（findAndModify、bulkWrite 单条操作）
	// 串行化，保证其相对于其他复合写操作的原子性。底层存储自身对单次
	// Put/Delete 已并发安全，此锁仅覆盖需要跨多次存储访问保持一致的场景。
	writeMu sync.Mutex
}

// Logger 抽象引擎所需的分级日志能力，与 internal/logger.Logger 的方法签名兼容，
// 便于直接注入项目日志器，也可在测试中替换。
type Logger interface {
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// nopEngineLogger 是无操作日志，作为未注入 Logger 时的默认值，避免到处判空。
type nopEngineLogger struct{}

func (nopEngineLogger) Warn(string, ...any)  {}
func (nopEngineLogger) Error(string, ...any) {}

// SetLogger 注入引擎日志器（用于记录以往被静默吞掉的关键错误：索引重建失败、
// oplog 落盘失败等）。传 nil 时保持无操作日志。返回引擎自身便于链式调用。
func (e *Engine) SetLogger(l Logger) *Engine {
	if l == nil {
		e.logger = nopEngineLogger{}
	} else {
		e.logger = l
	}
	if e.oplog != nil {
		e.oplog.logger = e.logger
	}
	return e
}

// EnablePlanCache 启用查询计划编译缓存。capacity 为缓存条目数上限（<=0 时不启用）。
// 适合高频重复查询场景（如仪表盘、轮询），可避免反复编译相同结构的过滤条件。
func (e *Engine) EnablePlanCache(capacity int) {
	if capacity > 0 {
		e.planCache = NewPlanCache(capacity)
	} else {
		e.planCache = nil
	}
}

// EnableDocCache 启用文档解码缓存。capacity 为缓存条目数上限（<=0 时不启用）。
//
// 该缓存仅用于只读匹配路径（如 Count / 无索引 Find 的谓词判定），命中时复用已解码
// 的共享文档，省去重复 bson.Unmarshal。写路径（update/delete）会主动使对应 key 失效，
// 且命中校验依赖原始字节比对，保证不会返回陈旧文档。适合读多写少、重复扫描的场景。
func (e *Engine) EnableDocCache(capacity int) {
	if capacity > 0 {
		e.docCache = NewDocCache(capacity)
	} else {
		e.docCache = nil
	}
}

// SetMaxDocumentSizeMB 设置单文档最大字节数限制（MB）。<=0 表示不限制。
// 写入时（Insert / Update / BulkWrite）会拒绝超限的文档，返回 BadValue 错误。
// 默认限制为 16MB（MongoDB 标准上限），由配置文件 storage.max_document_size_mb 控制。
func (e *Engine) SetMaxDocumentSizeMB(mb int) {
	if mb > 0 {
		e.maxDocBytes = int32(mb) << 20 // MB 转字节
	} else {
		e.maxDocBytes = 0
	}
}

// checkDocSize 校验序列化后的文档大小是否超过配置上限。
// 超限返回 BadValue 错误（对齐 MongoDB 对超大文档的拒绝语义）；未启用限制时始终通过。
func (e *Engine) checkDocSize(size int) error {
	if e.maxDocBytes > 0 && int32(size) > e.maxDocBytes {
		return errs.New(errs.CodeBadValue,
			fmt.Sprintf("文档大小 %d 字节超过上限 %d 字节", size, e.maxDocBytes))
	}
	return nil
}

// New 基于已打开的存储引擎创建数据库引擎。metrics 可为 nil。
// store 参数接受任意实现了 Store 接口的存储引擎。
// 构造时会从存储中加载已持久化的索引目录并重建内存索引（重启后索引自动恢复）。
func New(store Store, m *metrics.Metrics) *Engine {
	if m == nil {
		m = metrics.New()
	}
	e := &Engine{store: store, metrics: m, indexes: newIndexManager(store), logger: nopEngineLogger{}}
	// 默认启用内存 oplog：变更流（建议3）与主从复制（建议7）依赖它按序消费写事件。
	e.EnableOplog(0)
	// 尽力重建索引；加载失败不阻断引擎启动，仅退化为无二级索引（查询回退全扫描），
	// 但记录告警日志，便于运维感知“索引未恢复”的降级状态。
	if err := e.rebuildIndexes(); err != nil {
		e.logger.Warn("启动时重建索引失败，二级索引暂不可用（查询将回退全表扫描）", "err", err.Error())
	}
	return e
}

// rebuildIndexes 读取持久化的索引目录，逐个重建内存索引并回填文档。
// 重建过程不再重复写目录（persist=false），避免重复落盘。
func (e *Engine) rebuildIndexes() error {
	entries, err := loadCatalogEntries(e.store)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		coll := e.Collection(ent.NS)
		if err := e.indexes.create(ent.NS, ent.Name, ent.Keys, ent.ExpireAfter, false, coll.backfillIndex); err != nil {
			return err
		}
	}
	return nil
}

// Collection 返回指定命名空间（形如 "db.coll"）的集合句柄。
func (e *Engine) Collection(namespace string) *Collection {
	return &Collection{engine: e, namespace: namespace}
}

// Metrics 返回引擎的指标收集器，便于外部读取快照。
func (e *Engine) Metrics() *metrics.Metrics {
	return e.metrics
}

// SyncJournal 强制刷盘底层存储（含 WAL checkpoint），用于满足 writeConcern{j:true}
// 的持久化保证：调用返回后，此前的写入已确保落盘。
func (e *Engine) SyncJournal() error {
	return e.store.Sync()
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

	// 从节点只读：拒绝客户端直接写入。
	if err := c.engine.checkWritable(); err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}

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
	if err := c.engine.checkDocSize(len(raw)); err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	if err := c.engine.store.Put(key, raw); err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	// 维护该集合上的二级索引。
	c.engine.indexes.onInsert(c.namespace, doc, string(key))
	// 记录变更事件（供变更流/复制消费）。
	c.engine.recordOplog(opInsert, c.namespace, deepCopyDoc(doc))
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

// scanMatchingFilter 是带索引优化的匹配扫描：当过滤条件可命中某个二级索引的
// 等值/$in/范围约束时，直接按索引给出的候选主键定位文档（O(候选数)），
// 否则回退到全集合扫描。无论是否走索引，都会再用 matcher 复核，保证多条件过滤的正确性。
// 当 sortFields 非空且索引匹配时，候选主键已按索引顺序排列，可避免后续排序。
func (c *Collection) scanMatchingFilter(filter bson.M, matcher *query.Matcher, limit int, sortFields ...SortField) ([]bson.M, [][]byte, error) {
	// IDHACK 快路径：仅按标量 _id 等值时，直接主键直取（O(1)），避免全表扫描。
	if key, ok := c.idFastPathKey(filter); ok {
		return c.getByIDKey(key, matcher)
	}
	// 使用索引选择器（含 sort 匹配）。
	plan := c.engine.indexes.selectPlan(c.namespace, filter, sortFields)
	if plan.kind == planNone {
		// 无可用索引：回退全集合扫描。
		return c.scanMatching(matcher, limit)
	}

	docs := make([]bson.M, 0, len(plan.keys))
	keys := make([][]byte, 0, len(plan.keys))
	for _, key := range plan.keys {
		raw, err := c.engine.store.Get(key)
		if err != nil {
			// 候选主键可能因并发删除而失效，跳过即可。
			continue
		}
		var doc bson.M
		if err := bson.Unmarshal(raw, &doc); err != nil {
			return nil, nil, errs.Wrap(err, errs.CodeInternalError, "文档反序列化失败")
		}
		// 复核完整过滤条件（索引仅命中等值/范围部分）。
		if !matcher.Match(doc) {
			continue
		}
		docs = append(docs, doc)
		k := make([]byte, len(key))
		copy(k, key)
		keys = append(keys, k)
		if limit > 0 && len(docs) >= limit {
			break
		}
	}
	return docs, keys, nil
}

// scanForFind 供 FindWith 使用：执行索引选择并返回候选文档，同时报告结果是否
// 已按请求的排序键有序（ordered=true 时调用方可跳过内存排序，实现 sort 免排序）。
func (c *Collection) scanForFind(filter bson.M, matcher *query.Matcher, sortFields []SortField, limit int) ([]bson.M, bool, error) {
	// IDHACK 快路径：单条 _id 等值直取，结果天然有序（单条）。
	if key, ok := c.idFastPathKey(filter); ok {
		docs, _, err := c.getByIDKey(key, matcher)
		return docs, true, err
	}
	plan := c.engine.indexes.selectPlan(c.namespace, filter, sortFields)
	if plan.kind == planNone {
		docs, _, err := c.scanMatching(matcher, limit)
		return docs, false, err
	}

	// 判定索引给出的顺序是否恰好满足请求排序：单字段排序且方向与索引一致。
	ordered := plan.ordered && sortSatisfiedByIndex(sortFields, plan.indexKeys)

	docs := make([]bson.M, 0, len(plan.keys))
	for _, key := range plan.keys {
		raw, err := c.engine.store.Get(key)
		if err != nil {
			continue
		}
		var doc bson.M
		if err := bson.Unmarshal(raw, &doc); err != nil {
			return nil, false, errs.Wrap(err, errs.CodeInternalError, "文档反序列化失败")
		}
		if !matcher.Match(doc) {
			continue
		}
		docs = append(docs, doc)
	}
	return docs, ordered, nil
}

// sortSatisfiedByIndex 判断请求的排序键是否能由该索引的顺序直接满足。
// 仅支持单字段排序且字段与索引首字段一致（方向由 plan.ordered 已校验）。
func sortSatisfiedByIndex(sortFields []SortField, indexKeys []IndexKey) bool {
	if len(sortFields) != 1 || len(indexKeys) == 0 {
		return false
	}
	return sortFields[0].Field == indexKeys[0].Field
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
