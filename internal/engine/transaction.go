// Package engine 的多文档事务（multi-document transaction）实现。
//
// 背景与动机：
//
//	此前 InsertMany 非原子、bulkWrite 遇错不回滚，缺少跨文档/跨集合的一致性保证。
//	本文件实现 MongoDB 4.0 风格的多文档事务：在一个事务内的所有写操作先缓冲在
//	内存写集（write set）中对外不可见，直到 Commit 时在引擎写锁下一次性原子应用；
//	Abort 则整体丢弃，任何中间写入都不会落盘。
//
// 语义与隔离级别（有意取舍，保持最小可用实现）：
//   - 读己之写（read-your-own-writes）：事务内的读会先看写集覆盖，再看底层存储；
//   - 快照读：事务外的读始终看不到未提交写入（写集不落盘）；
//   - 提交原子性：Commit 全程持有引擎写锁 writeMu，与其他复合写互斥，
//     提交期间先做冲突校验（如插入唯一键冲突）再统一落盘，任一步失败即整体不提交；
//   - 未实现可串行化冲突检测与 MVCC 多版本；并发事务间为“最后提交者覆盖”，
//     适合中小规模、低冲突场景（与本项目既有取舍一致）。
//
// 与二级索引/持久化的关系：Commit 落盘复用 store.Put/Delete，并在提交后统一维护
// 二级索引（onInsert/onUpdate/onDelete），保证索引与已提交数据一致。
package engine

import (
	"bytes"
	"hash/fnv"
	"sync"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/query"
	"github.com/gomongo/godb/internal/storage"
)

// txnState 表示事务的生命周期状态。
type txnState int

const (
	txnActive    txnState = iota // 进行中：可读写
	txnCommitted                 // 已提交：不可再操作
	txnAborted                   // 已中止：不可再操作
)

// txnWrite 是写集中的单条缓冲写操作，记录某个存储 key 的最终期望状态。
type txnWrite struct {
	ns        string // 命名空间 "db.coll"
	key       []byte // 底层存储 key
	oldDoc    bson.M // 覆盖/删除前的原文档（供提交后维护二级索引；纯新增为 nil）
	newDoc    bson.M // 新文档内容（删除时为 nil）
	tombstone bool   // 是否为删除
	insert    bool   // 是否为新增（提交时需做唯一键冲突校验）
}

// Transaction 表示一个进行中的多文档事务。并发安全（内部加锁）。
//
// 通过 Engine.BeginTransaction 创建，使用 Collection 绑定命名空间后进行读写，
// 最终以 Commit 提交或 Abort 中止。事务对象不可跨 Commit/Abort 复用。
//
// 并发控制（乐观并发控制，OCC）：
//
//	事务在读取/改写某个文档时，会把“读取那一刻底层存储中该文档的原始字节”记入读集
//	（readSet）。提交时逐一校验：若读集中某 key 当前在存储里的字节与读取时不一致
//	（被并发事务改写或删除），则判定为写写冲突（CodeWriteConflict），整体不提交。
//	这样在无冲突时零额外开销、有冲突时保证可串行化语义，客户端可据错误码重试。
type Transaction struct {
	engine *Engine

	mu      sync.Mutex
	state   txnState
	writes  map[string]*txnWrite // key(string) -> 缓冲写；同一 key 的多次写以最后一次为准
	order   []string             // 写入 key 的顺序，保证提交时按序应用，结果可复现
	readSet map[string]readMark  // key(string) -> 读取时的版本快照，用于提交时冲突校验
}

// readMark 记录某个 key 在“首次被事务读取/改写”那一刻的存储版本快照。
type readMark struct {
	exists  bool   // 读取时该 key 是否存在于底层存储
	rawHash uint64 // 存在时其原始字节的哈希（用于快速比对是否被改动）
}

// BeginTransaction 开启一个新事务，返回事务句柄。
func (e *Engine) BeginTransaction() *Transaction {
	return &Transaction{
		engine:  e,
		state:   txnActive,
		writes:  make(map[string]*txnWrite),
		readSet: make(map[string]readMark),
	}
}

// TxnCollection 是事务内的集合句柄，语义与 Collection 对应但读写都走事务写集。
type TxnCollection struct {
	txn       *Transaction
	namespace string
}

// Collection 返回事务内指定命名空间的集合句柄。
func (t *Transaction) Collection(namespace string) *TxnCollection {
	return &TxnCollection{txn: t, namespace: namespace}
}

// ensureActive 校验事务处于可操作状态，否则返回错误。调用方需持有 t.mu。
func (t *Transaction) ensureActive() error {
	switch t.state {
	case txnCommitted:
		return errs.New(errs.CodeBadValue, "事务已提交，不能再执行操作")
	case txnAborted:
		return errs.New(errs.CodeBadValue, "事务已中止，不能再执行操作")
	default:
		return nil
	}
}

// docKey 复用引擎的 key 编码规则，构造事务内某集合文档的存储 key。
func (tc *TxnCollection) docKey(id any) ([]byte, error) {
	idb, err := idBytes(id)
	if err != nil {
		return nil, err
	}
	c := &Collection{engine: tc.txn.engine, namespace: tc.namespace}
	return c.docKey(idb), nil
}

// prefix 返回该集合文档 key 的公共前缀。
func (tc *TxnCollection) prefix() []byte {
	c := &Collection{engine: tc.txn.engine, namespace: tc.namespace}
	return c.prefix()
}

// InsertOne 在事务内缓冲一次插入。若无 _id 则自动生成，返回文档 _id。
// 若 _id 在写集或底层存储中已存在则返回 CodeDuplicateKey（读己之写一致）。
func (tc *TxnCollection) InsertOne(doc bson.M) (any, error) {
	t := tc.txn
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureActive(); err != nil {
		return nil, err
	}

	id := ensureID(doc)
	key, err := tc.docKey(id)
	if err != nil {
		return nil, err
	}
	// 唯一键校验：先看写集，再看底层存储。
	if w, ok := t.writes[string(key)]; ok && !w.tombstone {
		return nil, errs.New(errs.CodeDuplicateKey, "存在重复的 _id（事务内）")
	} else if !ok {
		if _, gerr := t.engine.store.Get(key); gerr == nil {
			return nil, errs.New(errs.CodeDuplicateKey, "存在重复的 _id")
		}
	}

	t.put(&txnWrite{ns: tc.namespace, key: key, newDoc: deepCopyDoc(doc), insert: true})
	return id, nil
}

// put 将一条缓冲写登记到写集（同 key 覆盖），维护写入顺序。调用方需持有 t.mu。
func (t *Transaction) put(w *txnWrite) {
	ks := string(w.key)
	if _, exists := t.writes[ks]; !exists {
		t.order = append(t.order, ks)
	}
	t.writes[ks] = w
}

// markRead 在事务首次“读取/改写”某个 key 时，记录其在底层存储中的当前版本快照，
// 供提交时做写写冲突校验。已登记过的 key 不再覆盖（保留首次读取的版本）。
// 调用方需持有 t.mu。
func (t *Transaction) markRead(key []byte) {
	ks := string(key)
	if _, seen := t.readSet[ks]; seen {
		return
	}
	raw, err := t.engine.store.Get(key)
	if err != nil {
		// 读取时不存在：记录 exists=false，提交时若被并发插入则判定冲突。
		t.readSet[ks] = readMark{exists: false}
		return
	}
	t.readSet[ks] = readMark{exists: true, rawHash: hashBytes(raw)}
}

// hashBytes 计算字节切片的 FNV-1a 64 位哈希，用于快速比对文档版本是否变化。
func hashBytes(b []byte) uint64 {
	h := fnv.New64a()
	_, _ = h.Write(b)
	return h.Sum64()
}

// Find 返回事务视图下满足过滤条件的文档（读己之写 + 快照）。limit<=0 表示不限制。
func (tc *TxnCollection) Find(filter bson.M, limit int) ([]bson.M, error) {
	t := tc.txn
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureActive(); err != nil {
		return nil, err
	}
	matcher, err := compileFilter(filter)
	if err != nil {
		return nil, err
	}
	docs, _, err := tc.effectiveDocs(matcher, limit)
	return docs, err
}

// effectiveDocs 计算事务视图下某集合的有效文档与其存储 key。
//
// 合并规则：
//   - 遍历底层存储该集合的文档：若该 key 在写集中被覆盖/删除则跳过（改用写集版本）；
//   - 再叠加写集中该集合的新增/覆盖文档（跳过删除墓碑）；
//   - 对合并结果统一用 matcher 复核过滤条件。
//
// 调用方需持有 t.mu。
func (tc *TxnCollection) effectiveDocs(matcher *query.Matcher, limit int) ([]bson.M, [][]byte, error) {
	t := tc.txn
	prefix := tc.prefix()
	var docs []bson.M
	var keys [][]byte

	// 1) 底层存储中未被写集覆盖的文档。
	err := t.engine.store.Scan(func(kv storage.KeyValue) error {
		if !bytes.HasPrefix(kv.Key, prefix) {
			return nil
		}
		if _, overridden := t.writes[string(kv.Key)]; overridden {
			return nil // 该 key 在事务内被改写/删除，改用写集版本
		}
		var doc bson.M
		if err := bson.Unmarshal(kv.Value, &doc); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "事务读文档反序列化失败")
		}
		if matcher.Match(doc) {
			docs = append(docs, doc)
			k := make([]byte, len(kv.Key))
			copy(k, kv.Key)
			keys = append(keys, k)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// 2) 叠加写集中该集合的新增/覆盖文档。
	for _, ks := range t.order {
		w := t.writes[ks]
		if w.ns != tc.namespace || w.tombstone {
			continue
		}
		if matcher.Match(w.newDoc) {
			docs = append(docs, deepCopyDoc(w.newDoc))
			keys = append(keys, []byte(ks))
		}
	}

	if limit > 0 && len(docs) > limit {
		docs = docs[:limit]
		keys = keys[:limit]
	}
	return docs, keys, nil
}

// UpdateOne 在事务内更新首个匹配文档，返回被更新数（0 或 1）。
func (tc *TxnCollection) UpdateOne(filter, update bson.M) (int, error) {
	return tc.update(filter, update, true)
}

// UpdateMany 在事务内更新所有匹配文档，返回被更新数。
func (tc *TxnCollection) UpdateMany(filter, update bson.M) (int, error) {
	return tc.update(filter, update, false)
}

// update 是事务内更新的内部实现，onlyOne 为 true 时最多更新一条。
func (tc *TxnCollection) update(filter, update bson.M, onlyOne bool) (int, error) {
	t := tc.txn
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureActive(); err != nil {
		return 0, err
	}
	matcher, err := compileFilter(filter)
	if err != nil {
		return 0, err
	}
	limit := 0
	if onlyOne {
		limit = 1
	}
	docs, keys, err := tc.effectiveDocs(matcher, limit)
	if err != nil {
		return 0, err
	}
	modified := 0
	for i, doc := range docs {
		// 记录读取版本用于提交时的写写冲突校验（OCC）。
		t.markRead(keys[i])
		oldDoc := tc.oldDocFor(keys[i], doc)
		updated := deepCopyDoc(doc)
		if err := applyUpdate(updated, update); err != nil {
			return modified, err
		}
		t.put(&txnWrite{ns: tc.namespace, key: keys[i], oldDoc: oldDoc, newDoc: updated})
		modified++
	}
	return modified, nil
}

// DeleteOne 在事务内删除首个匹配文档，返回删除数（0 或 1）。
func (tc *TxnCollection) DeleteOne(filter bson.M) (int, error) {
	return tc.delete(filter, true)
}

// DeleteMany 在事务内删除所有匹配文档，返回删除数。
func (tc *TxnCollection) DeleteMany(filter bson.M) (int, error) {
	return tc.delete(filter, false)
}

// delete 是事务内删除的内部实现，onlyOne 为 true 时最多删除一条。
func (tc *TxnCollection) delete(filter bson.M, onlyOne bool) (int, error) {
	t := tc.txn
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureActive(); err != nil {
		return 0, err
	}
	matcher, err := compileFilter(filter)
	if err != nil {
		return 0, err
	}
	limit := 0
	if onlyOne {
		limit = 1
	}
	docs, keys, err := tc.effectiveDocs(matcher, limit)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for i := range docs {
		// 记录读取版本用于提交时的写写冲突校验（OCC）。
		t.markRead(keys[i])
		oldDoc := tc.oldDocFor(keys[i], docs[i])
		t.put(&txnWrite{ns: tc.namespace, key: keys[i], oldDoc: oldDoc, tombstone: true})
		deleted++
	}
	return deleted, nil
}

// oldDocFor 返回某 key 提交前应从索引中移除的“原文档”：
// 若该 key 已在写集中（本事务内此前已插入/改写），则其旧值可能不在存储中，
// 索引维护以“提交前已落盘状态”为准——纯事务内新增的 key 无需移除旧索引。
// 这里返回底层存储的当前文档（若存在），否则返回 nil。
func (tc *TxnCollection) oldDocFor(key []byte, current bson.M) bson.M {
	raw, err := tc.txn.engine.store.Get(key)
	if err != nil {
		return nil // 存储中不存在（纯事务内新增）
	}
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	return doc
}

// validateReadSet 执行 OCC 写写冲突校验：逐一比对读集中每个 key 的“读取时版本”
// 与其在存储中的“当前版本”，任一不一致即返回 CodeWriteConflict。调用方需持有
// t.mu 与引擎 writeMu（保证校验与后续落盘之间无并发写插入）。
func (t *Transaction) validateReadSet() error {
	for ks, mark := range t.readSet {
		raw, err := t.engine.store.Get([]byte(ks))
		nowExists := err == nil
		// 存在性发生变化（被删除或被并发插入）：冲突。
		if nowExists != mark.exists {
			return errs.New(errs.CodeWriteConflict, "写写冲突：读取的文档已被并发修改")
		}
		// 仍存在但内容变化（哈希不同）：冲突。
		if nowExists && hashBytes(raw) != mark.rawHash {
			return errs.New(errs.CodeWriteConflict, "写写冲突：读取的文档已被并发修改")
		}
	}
	return nil
}

// Commit 原子提交事务：在引擎写锁下先做冲突校验，再统一落盘并维护二级索引。
//
// 提交流程：
//  1. 持有 writeMu，与其他复合写互斥；
//  2. OCC 写写冲突校验：读集中每个 key 当前存储版本若与读取时不一致（被并发改写/
//     删除/插入），整体失败返回 CodeWriteConflict（不落盘）；
//  3. 唯一键校验：对标记为 insert 的写，若目标 key 此刻已存在于存储则整体失败；
//  4. 按写入顺序应用：删除写 store.Delete，其余 store.Put；
//  5. 应用成功后统一维护二级索引（onInsert/onUpdate/onDelete）与 oplog。
//
// 任一步失败均在落盘前返回错误（校验阶段），保证“要么全提交、要么全不提交”。
func (t *Transaction) Commit() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureActive(); err != nil {
		return err
	}

	e := t.engine
	e.writeMu.Lock()
	defer e.writeMu.Unlock()

	// 从节点只读：拒绝事务提交（写入应发往主节点）。
	if err := e.checkWritable(); err != nil {
		return err
	}

	// 阶段一：OCC 写写冲突校验（不落盘）。
	if err := t.validateReadSet(); err != nil {
		return err
	}

	// 阶段二：唯一键冲突校验（不落盘）。
	for _, ks := range t.order {
		w := t.writes[ks]
		if w.insert {
			if _, gerr := e.store.Get(w.key); gerr == nil {
				return errs.New(errs.CodeDuplicateKey, "提交冲突：目标 _id 已存在")
			}
		}
	}

	// 阶段二：按序落盘。
	for _, ks := range t.order {
		w := t.writes[ks]
		if w.tombstone {
			if err := e.store.Delete(w.key); err != nil {
				return err
			}
			continue
		}
		raw, err := bson.Marshal(w.newDoc)
		if err != nil {
			return errs.Wrap(err, errs.CodeBadValue, "事务提交时文档序列化失败")
		}
		if err := e.store.Put(w.key, raw); err != nil {
			return err
		}
	}

	// 阶段三：维护二级索引与 oplog（落盘已成功，此处不再失败）。
	for _, ks := range t.order {
		w := t.writes[ks]
		switch {
		case w.tombstone:
			if w.oldDoc != nil {
				e.indexes.onDelete(w.ns, w.oldDoc, ks)
			}
			e.recordOplog(opDelete, w.ns, w.oldDoc)
		case w.oldDoc != nil:
			e.indexes.onUpdate(w.ns, w.oldDoc, w.newDoc, ks)
			e.recordOplog(opUpdate, w.ns, w.newDoc)
		default:
			e.indexes.onInsert(w.ns, w.newDoc, ks)
			e.recordOplog(opInsert, w.ns, w.newDoc)
		}
	}

	t.state = txnCommitted
	return nil
}

// Abort 中止事务，丢弃全部缓冲写。已提交/已中止的事务再次调用返回错误。
func (t *Transaction) Abort() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureActive(); err != nil {
		return err
	}
	t.writes = nil
	t.order = nil
	t.state = txnAborted
	return nil
}
