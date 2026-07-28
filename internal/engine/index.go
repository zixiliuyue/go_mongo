// Package engine 的二级索引（secondary index）实现。
//
// 背景：底层存储仅对主键（命名空间 + _id）建立了哈希索引，普通查询需要全集合
// 扫描（O(n)）。二级索引在引擎层为指定字段建立“字段值 -> 文档主键集合”的倒排
// 映射，使等值查询可从 O(n) 降为接近 O(1) 的候选定位。
//
// 设计要点与取舍：
//   - 索引常驻内存，由引擎在插入/更新/删除时同步维护，保证与数据一致；
//   - 支持单字段与复合字段的“等值”命中（compound equality prefix 不在范围内，
//     仅当过滤条件覆盖索引全部字段的等值时命中）；
//   - 创建索引时会遍历现有文档完成回填（backfill）；
//   - 索引不持久化到磁盘：进程重启后需重新创建（与本项目聚焦点一致，作为已知取舍）。
//
// 并发安全：indexManager 内部使用读写锁保护，读多写少场景下开销低。
package engine

import (
	"bytes"
	"sync"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/storage"
)

// IndexKey 描述索引中的单个字段及其排序方向（方向仅用于展示，等值命中不依赖它）。
type IndexKey struct {
	Field string // 字段名（支持点号嵌套路径）
	Order int    // 1 升序 / -1 降序
}

// index 是单个二级索引的内存结构。
type index struct {
	name        string              // 索引名
	keys        []IndexKey          // 索引字段（有序，复合索引按此顺序取值编码）
	buckets     map[string][]string // 编码后的字段值 -> 文档存储 key（字符串形式）集合
	expireAfter int                 // TTL 过期秒数；>0 表示这是一个 TTL 索引（仅单字段有效）
}

// newIndex 创建一个空索引。
func newIndex(name string, keys []IndexKey) *index {
	return &index{name: name, keys: keys, buckets: make(map[string][]string)}
}

// encodeValues 将文档在索引字段上的取值编码为可比较的 bucket 键。
// 返回 ok=false 表示某个索引字段在文档中缺失（该文档不进入索引，稀疏语义）。
func (idx *index) encodeValues(doc bson.M) (string, bool) {
	tuple := make(bson.D, 0, len(idx.keys))
	for _, k := range idx.keys {
		v, found := resolvePath(doc, k.Field)
		if !found {
			return "", false
		}
		tuple = append(tuple, bson.E{Key: k.Field, Value: v})
	}
	raw, err := bson.Marshal(tuple)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// add 将文档主键加入索引。
func (idx *index) add(doc bson.M, docKey string) {
	vk, ok := idx.encodeValues(doc)
	if !ok {
		return
	}
	idx.buckets[vk] = append(idx.buckets[vk], docKey)
}

// remove 将文档主键从索引对应桶中移除。
func (idx *index) remove(doc bson.M, docKey string) {
	vk, ok := idx.encodeValues(doc)
	if !ok {
		return
	}
	bucket := idx.buckets[vk]
	for i, k := range bucket {
		if k == docKey {
			bucket = append(bucket[:i], bucket[i+1:]...)
			break
		}
	}
	if len(bucket) == 0 {
		delete(idx.buckets, vk)
	} else {
		idx.buckets[vk] = bucket
	}
}

// indexManager 管理某个引擎下所有命名空间的二级索引。
type indexManager struct {
	mu    sync.RWMutex
	byNS  map[string]map[string]*index // namespace -> indexName -> *index
	store Store                        // 底层存储，用于持久化索引目录；可为 nil（不持久化）
}

// newIndexManager 创建索引管理器。store 用于索引目录持久化，传 nil 表示纯内存模式。
func newIndexManager(store Store) *indexManager {
	return &indexManager{byNS: make(map[string]map[string]*index), store: store}
}

// create 在指定命名空间创建索引；若同名索引已存在则视为幂等成功（不重复回填）。
// backfill 用于遍历现有文档完成回填，由调用方提供（避免 indexManager 反向依赖 Collection）。
// persist 为 true 时将索引目录写入存储（重启后可恢复）；从磁盘重建时应传 false。
// expireAfter>0 时该索引为 TTL 索引（仅对单字段索引生效）。
func (m *indexManager) create(ns, name string, keys []IndexKey, expireAfter int, persist bool, backfill func(add func(doc bson.M, key string)) error) error {
	if name == "" {
		return errs.New(errs.CodeBadValue, "索引名不能为空")
	}
	if len(keys) == 0 {
		return errs.New(errs.CodeBadValue, "索引至少需要一个字段")
	}
	if expireAfter > 0 && len(keys) != 1 {
		return errs.New(errs.CodeBadValue, "TTL 索引仅支持单字段")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	nsIdx, ok := m.byNS[ns]
	if !ok {
		nsIdx = make(map[string]*index)
		m.byNS[ns] = nsIdx
	}
	if _, exists := nsIdx[name]; exists {
		return nil // 幂等：同名索引已存在
	}

	idx := newIndex(name, keys)
	idx.expireAfter = expireAfter
	// 回填现有文档。
	if backfill != nil {
		if err := backfill(idx.add); err != nil {
			return err
		}
	}
	// 先持久化目录，成功后再登记到内存，保证内存与磁盘一致。
	if persist {
		if err := persistCatalog(m.store, catalogEntry{NS: ns, Name: name, Keys: keys, ExpireAfter: expireAfter}); err != nil {
			return err
		}
	}
	nsIdx[name] = idx
	return nil
}

// drop 删除指定命名空间下的索引，返回是否确有索引被删除。同时移除持久化目录。
func (m *indexManager) drop(ns, name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	nsIdx, ok := m.byNS[ns]
	if !ok {
		return false
	}
	if _, exists := nsIdx[name]; !exists {
		return false
	}
	delete(nsIdx, name)
	// 删除持久化目录（失败不影响内存删除结果，仅记录语义之外）。
	_ = deleteCatalog(m.store, ns, name)
	return true
}

// list 返回指定命名空间下所有索引的定义（用于 listIndexes）。
func (m *indexManager) list(ns string) []*index {
	m.mu.RLock()
	defer m.mu.RUnlock()
	nsIdx := m.byNS[ns]
	out := make([]*index, 0, len(nsIdx))
	for _, idx := range nsIdx {
		out = append(out, idx)
	}
	return out
}

// onInsert 在文档插入后维护所有相关索引。
func (m *indexManager) onInsert(ns string, doc bson.M, docKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, idx := range m.byNS[ns] {
		idx.add(doc, docKey)
	}
}

// onDelete 在文档删除后维护所有相关索引。
func (m *indexManager) onDelete(ns string, doc bson.M, docKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, idx := range m.byNS[ns] {
		idx.remove(doc, docKey)
	}
}

// onUpdate 在文档更新后维护所有相关索引：先移除旧值再加入新值。
func (m *indexManager) onUpdate(ns string, oldDoc, newDoc bson.M, docKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, idx := range m.byNS[ns] {
		idx.remove(oldDoc, docKey)
		idx.add(newDoc, docKey)
	}
}

// lookup 尝试用某个索引加速给定过滤条件，返回候选文档存储 key 列表。
// 命中条件：存在一个索引，其全部字段都在 filter 中有“等值”约束。
// 返回 ok=false 表示无可用索引，调用方应回退到全集合扫描。
func (m *indexManager) lookup(ns string, filter bson.M) ([][]byte, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	keys, _, _, ok := m.selectIndex(ns, filter)
	return keys, ok
}

// lookupPlan 与 lookup 语义一致，但额外返回命中的索引名与索引字段定义，
// 供 explain 命令展示查询计划（winningPlan）使用。
func (m *indexManager) lookupPlan(ns string, filter bson.M) ([][]byte, string, []IndexKey, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.selectIndex(ns, filter)
}

// selectIndex 在持有读锁的前提下为过滤条件选择可命中的索引。
// 返回：候选文档 key、命中的索引名、索引字段定义、是否命中。
// 选择顺序：先尝试等值索引（最精确、候选集最小），再尝试单字段范围索引。
// 抽出该辅助方法避免 lookup 与 lookupPlan 各自重复取锁造成的嵌套加锁。
func (m *indexManager) selectIndex(ns string, filter bson.M) ([][]byte, string, []IndexKey, bool) {
	nsIdx := m.byNS[ns]
	if len(nsIdx) == 0 || len(filter) == 0 {
		return nil, "", nil, false
	}

	// 优先等值命中。
	for _, idx := range nsIdx {
		if vk, ok := buildLookupKey(idx, filter); ok {
			bucket := idx.buckets[vk]
			keys := make([][]byte, 0, len(bucket))
			for _, k := range bucket {
				keys = append(keys, []byte(k))
			}
			return keys, idx.name, idx.keys, true
		}
	}

	// 其次范围命中（单字段索引 + 纯范围操作符）。
	return m.rangeLookup(ns, filter)
}

// buildLookupKey 检查 filter 是否为该索引全部字段提供了等值约束，
// 若是则构造对应的 bucket 键。等值约束支持字面量与 {$eq: v} 两种写法。
func buildLookupKey(idx *index, filter bson.M) (string, bool) {
	tuple := make(bson.D, 0, len(idx.keys))
	for _, k := range idx.keys {
		v, ok := equalityValue(filter[k.Field])
		if !ok {
			return "", false
		}
		tuple = append(tuple, bson.E{Key: k.Field, Value: v})
	}
	raw, err := bson.Marshal(tuple)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// equalityValue 从过滤值中提取“等值”目标：字面量直接返回；{$eq: v} 提取 v；
// 含其他操作符（如 $gt）或不存在时返回 ok=false（无法用等值索引命中）。
func equalityValue(v any) (any, bool) {
	if v == nil {
		return nil, false
	}
	m, isDoc := asBSONM(v)
	if !isDoc {
		// 字面量等值：{field: value}
		return v, true
	}
	// 操作符文档：仅当恰为 {$eq: value} 时可命中。
	if len(m) == 1 {
		if eq, ok := m["$eq"]; ok {
			return eq, true
		}
	}
	return nil, false
}

// ---- Collection 层的索引 API ----

// IndexInfo 描述一个索引的对外元信息（用于 listIndexes）。
type IndexInfo struct {
	Name        string     // 索引名
	Keys        []IndexKey // 索引字段定义
	ExpireAfter int        // TTL 过期秒数；>0 表示 TTL 索引
}

// CreateIndex 在集合上创建一个二级索引，并回填现有文档。
// 同名索引已存在时为幂等成功。索引目录会持久化到存储，进程重启后自动恢复。
func (c *Collection) CreateIndex(name string, keys []IndexKey) error {
	return c.engine.indexes.create(c.namespace, name, keys, 0, true, c.backfillIndex)
}

// CreateTTLIndex 在集合上创建一个 TTL 索引（单字段），expireAfter 为过期秒数。
// 后台回收器会周期性删除“索引字段时间值 + expireAfter < now”的文档。
func (c *Collection) CreateTTLIndex(name string, key IndexKey, expireAfter int) error {
	return c.engine.indexes.create(c.namespace, name, []IndexKey{key}, expireAfter, true, c.backfillIndex)
}

// backfillIndex 遍历集合现有文档，逐一加入索引（供创建与重建复用）。
func (c *Collection) backfillIndex(add func(doc bson.M, key string)) error {
	prefix := c.prefix()
	return c.engine.store.Scan(func(kv storage.KeyValue) error {
		if !bytes.HasPrefix(kv.Key, prefix) {
			return nil
		}
		var doc bson.M
		if err := bson.Unmarshal(kv.Value, &doc); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "回填索引时文档反序列化失败")
		}
		add(doc, string(kv.Key))
		return nil
	})
}

// DropIndex 删除集合上的指定索引，返回是否确有索引被删除。
func (c *Collection) DropIndex(name string) bool {
	return c.engine.indexes.drop(c.namespace, name)
}

// ListIndexes 返回集合上所有二级索引的元信息。
func (c *Collection) ListIndexes() []IndexInfo {
	idxs := c.engine.indexes.list(c.namespace)
	out := make([]IndexInfo, 0, len(idxs))
	for _, idx := range idxs {
		out = append(out, IndexInfo{Name: idx.name, Keys: idx.keys, ExpireAfter: idx.expireAfter})
	}
	return out
}
