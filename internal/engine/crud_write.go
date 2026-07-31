// Package engine 的复合写操作：findAndModify 与 bulkWrite。
//
// 这两类操作都属于“读-改-写”复合语义，需要相对于彼此保持原子性，
// 因此统一在引擎级写锁 writeMu 的保护下执行；底层存储对单次 Put/Delete
// 已并发安全，此锁仅覆盖需要跨多次存储访问保持一致的场景。
//
// 与标准 MongoDB 的偏差（有意取舍，详见 docs/API.md）：
//   - findAndModify 的 upsert 文档构造仅从 query 中提取“等值标量字段”作为基础，
//     不解析 $ 操作符条件（如 {a: {$gt: 1}} 不会把 a 写入新文档）；
//   - bulkWrite 的 ordered=false（无序）在遇错时继续执行剩余操作并汇总错误，
//     但不提供跨操作的事务回滚（与本项目“无事务”的已知限制一致）。
package engine

import (
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/query"
)

// FindAndModifyOptions 承载 findAndModify 的全部选项。
type FindAndModifyOptions struct {
	Query  bson.M      // 匹配条件
	Sort   []SortField // 多字段排序，决定在多条匹配时选中哪一条
	Update bson.M      // 更新文档（操作符或整体替换）；Remove=true 时忽略
	Remove bool        // 为 true 表示删除匹配到的文档
	New    bool        // 为 true 返回修改后的文档，否则返回修改前的原始文档
	Upsert bool        // 未匹配时是否插入新文档（Remove=true 时无意义）
	Fields bson.M      // 返回文档的字段投影（可选）
}

// FindAndModifyResult 是 findAndModify 的结果。
type FindAndModifyResult struct {
	Value           bson.M // 返回的文档（可能为 nil）
	UpdatedExisting bool   // 是否更新了已存在的文档
	Upserted        any    // upsert 新插入文档的 _id（未发生 upsert 时为 nil）
}

// FindAndModify 原子地查找并修改（或删除）单个文档。
//
// 语义遵循 MongoDB：
//   - 按 Query + Sort 选中首个匹配文档；
//   - Remove=true：删除该文档并返回其原始内容；
//   - 否则应用 Update：New=false 返回修改前文档，New=true 返回修改后文档；
//   - 未匹配且 Upsert=true：插入由 Query 等值字段 + Update 构造的新文档；
//   - 未匹配且 Upsert=false：Value 为 nil（未找到）。
//
// 返回的文档会按 Fields 投影裁剪（若提供）。
func (c *Collection) FindAndModify(opts FindAndModifyOptions) (FindAndModifyResult, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()

	// 参数校验：remove 与 update 互斥且至少其一。
	if opts.Remove && len(opts.Update) > 0 {
		return FindAndModifyResult{}, errs.New(errs.CodeBadValue, "findAndModify 不能同时指定 remove 与 update")
	}
	if !opts.Remove && opts.Update == nil {
		return FindAndModifyResult{}, errs.New(errs.CodeBadValue, "findAndModify 必须指定 update 或 remove")
	}
	if opts.Remove && opts.Upsert {
		return FindAndModifyResult{}, errs.New(errs.CodeBadValue, "findAndModify 的 remove 与 upsert 不能同时为真")
	}

	proj, err := compileProjection(opts.Fields)
	if err != nil {
		return FindAndModifyResult{}, err
	}

	// 从节点只读：拒绝客户端直接写入。
	if err := c.engine.checkWritable(); err != nil {
		c.engine.metrics.IncError()
		return FindAndModifyResult{}, err
	}

	// 复合读-改-写：全程持有写锁保证原子性。
	c.engine.writeMu.Lock()
	defer c.engine.writeMu.Unlock()

	doc, key, found, err := c.findOneForModify(opts.Query, opts.Sort)
	if err != nil {
		c.engine.metrics.IncError()
		return FindAndModifyResult{}, err
	}

	switch {
	case found && opts.Remove:
		return c.famRemove(doc, key, proj)
	case found:
		return c.famUpdate(doc, key, opts, proj)
	case opts.Upsert && !opts.Remove:
		return c.famUpsert(opts, proj)
	default:
		// 未匹配且非 upsert：返回空值。
		return FindAndModifyResult{Value: nil}, nil
	}
}

// findOneForModify 在写锁保护下选中首个匹配文档，返回其副本、存储 key 与是否命中。
func (c *Collection) findOneForModify(query bson.M, sort []SortField) (bson.M, []byte, bool, error) {
	matcher, err := compileFilter(query)
	if err != nil {
		return nil, nil, false, err
	}
	// 有排序时需取全量再排序选首条；无排序时取首个匹配即可。
	limit := 1
	if len(sort) > 0 {
		limit = 0
	}
	docs, keys, err := c.scanMatchingFilter(query, matcher, limit)
	if err != nil {
		return nil, nil, false, err
	}
	if len(docs) == 0 {
		return nil, nil, false, nil
	}
	if len(sort) > 0 {
		idx := argMinBySort(docs, sort)
		return docs[idx], keys[idx], true, nil
	}
	return docs[0], keys[0], true, nil
}

// argMinBySort 返回按 sort 规则排序后应排在首位的文档下标，避免整体排序开销。
func argMinBySort(docs []bson.M, sort []SortField) int {
	best := 0
	for i := 1; i < len(docs); i++ {
		if lessBySort(docs[i], docs[best], sort) {
			best = i
		}
	}
	return best
}

// lessBySort 依据多级排序键判断 a 是否应排在 b 之前。
func lessBySort(a, b bson.M, sort []SortField) bool {
	for _, sf := range sort {
		cmp := compareByField(a, b, sf.Field)
		if cmp == 0 {
			continue
		}
		if sf.Order == 1 {
			return cmp < 0
		}
		return cmp > 0
	}
	return false
}

// compareByField 比较两个文档在指定字段上的值，返回 -1/0/1。
func compareByField(a, b bson.M, field string) int {
	return query.CompareValues(a[field], b[field])
}

// famRemove 执行 findAndModify 的删除分支。
func (c *Collection) famRemove(doc bson.M, key []byte, proj *projection) (FindAndModifyResult, error) {
	c.engine.metrics.IncOp(metrics.OpDelete)
	original := deepCopyDoc(doc)
	if err := c.engine.store.Delete(key); err != nil {
		c.engine.metrics.IncError()
		return FindAndModifyResult{}, err
	}
	c.engine.indexes.onDelete(c.namespace, doc, string(key))
	c.engine.recordOplog(opDelete, c.namespace, original)
	return FindAndModifyResult{Value: applyProjection(proj, original), UpdatedExisting: false}, nil
}

// famUpdate 执行 findAndModify 的更新分支，按 New 返回更新前或更新后文档。
func (c *Collection) famUpdate(doc bson.M, key []byte, opts FindAndModifyOptions, proj *projection) (FindAndModifyResult, error) {
	c.engine.metrics.IncOp(metrics.OpUpdate)
	original := deepCopyDoc(doc)

	updated := deepCopyDoc(doc)
	if err := applyUpdate(updated, opts.Update); err != nil {
		c.engine.metrics.IncError()
		return FindAndModifyResult{}, err
	}
	if err := c.persistUpdated(key, updated); err != nil {
		c.engine.metrics.IncError()
		return FindAndModifyResult{}, err
	}
	c.engine.indexes.onUpdate(c.namespace, original, updated, string(key))
	c.engine.recordOplog(opUpdate, c.namespace, deepCopyDoc(updated))

	ret := original
	if opts.New {
		ret = updated
	}
	return FindAndModifyResult{Value: applyProjection(proj, ret), UpdatedExisting: true}, nil
}

// famUpsert 执行 findAndModify 未匹配时的插入分支。
func (c *Collection) famUpsert(opts FindAndModifyOptions, proj *projection) (FindAndModifyResult, error) {
	c.engine.metrics.IncOp(metrics.OpInsert)
	newDoc, err := buildUpsertDoc(opts.Query, opts.Update)
	if err != nil {
		c.engine.metrics.IncError()
		return FindAndModifyResult{}, err
	}
	id, err := c.insertLocked(newDoc)
	if err != nil {
		c.engine.metrics.IncError()
		return FindAndModifyResult{}, err
	}
	res := FindAndModifyResult{UpdatedExisting: false, Upserted: id}
	// upsert 时：New=false 按 MongoDB 语义返回 nil；New=true 返回新文档。
	if opts.New {
		res.Value = applyProjection(proj, deepCopyDoc(newDoc))
	}
	return res, nil
}

// persistUpdated 将更新后的文档序列化并覆盖写入（key 不变）。
func (c *Collection) persistUpdated(key []byte, doc bson.M) error {
	raw, err := bson.Marshal(doc)
	if err != nil {
		return errs.Wrap(err, errs.CodeInternalError, "更新后文档序列化失败")
	}
	return c.engine.store.Put(key, raw)
}

// insertLocked 是不额外加锁的插入实现，供已持有 writeMu 的复合操作复用。
// 语义与 InsertOne 一致：补齐 _id、唯一键校验、落盘并维护二级索引。
func (c *Collection) insertLocked(doc bson.M) (any, error) {
	id := ensureID(doc)
	idb, err := idBytes(id)
	if err != nil {
		return nil, err
	}
	key := c.docKey(idb)
	if _, gerr := c.engine.store.Get(key); gerr == nil {
		return nil, errs.New(errs.CodeDuplicateKey, "存在重复的 _id")
	}
	raw, err := bson.Marshal(doc)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeBadValue, "文档序列化失败")
	}
	if err := c.engine.checkDocSize(len(raw)); err != nil {
		return nil, err
	}
	if err := c.engine.store.Put(key, raw); err != nil {
		return nil, err
	}
	c.engine.indexes.onInsert(c.namespace, doc, string(key))
	c.engine.recordOplog(opInsert, c.namespace, deepCopyDoc(doc))
	return id, nil
}

// buildUpsertDoc 依据 query 的等值标量字段与 update 构造 upsert 的新文档。
//
// 处理规则（对齐 MongoDB 的常见行为，见文件头“偏差说明”）：
//   - 先把 query 中非 $ 前缀、且值不是操作符文档的字段作为基础字段；
//   - 若 update 含操作符：在基础文档上应用这些操作符；
//   - 若 update 为整体替换文档：用其字段覆盖（保留由 query 带入的 _id，若有）。
//
// 返回 update 应用过程中的错误（如非法操作符）。此前该错误被静默忽略，导致
// upsert 出一个不完整文档，而普通 update 路径却会返回同样的错误 —— 行为不一致；
// 现予以修正，使 upsert 与 update 对非法 update 文档的处理保持一致。
func buildUpsertDoc(query, update bson.M) (bson.M, error) {
	base := bson.M{}
	for k, v := range query {
		if len(k) > 0 && k[0] == '$' {
			continue // 顶层逻辑操作符（$and 等）不带入
		}
		if _, isOpDoc := operatorDoc(v); isOpDoc {
			continue // 形如 {$gt: 1} 的条件不带入具体值
		}
		base[k] = v
	}
	// applyUpdate 对“无操作符”视为整体替换（保留 _id），对“有操作符”原地修改。
	if err := applyUpdate(base, update); err != nil {
		return nil, err
	}
	return base, nil
}

// operatorDoc 判断值是否为“操作符文档”（含以 $ 开头的键），返回其 bson.M 形式。
func operatorDoc(v any) (bson.M, bool) {
	m, ok := asBSONM(v)
	if !ok {
		return nil, false
	}
	for k := range m {
		if len(k) > 0 && k[0] == '$' {
			return m, true
		}
	}
	return nil, false
}

// applyProjection 对返回文档应用投影；proj 为 nil 时原样返回。
func applyProjection(proj *projection, doc bson.M) bson.M {
	if proj == nil || doc == nil {
		return doc
	}
	return proj.apply(doc)
}
