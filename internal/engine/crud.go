// Package engine 的查询、更新与删除操作实现。
//
// 本文件在集合层实现 Find / UpdateOne / UpdateMany / DeleteOne / DeleteMany，
// 并实现 MongoDB 常用的更新操作符（$set / $unset / $inc / $push / $pull / $addToSet）。
package engine

import (
	"bytes"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/bsonutil"
	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/query"
	"github.com/gomongo/godb/internal/storage"
)

// Find 返回所有满足过滤条件的文档。limit<=0 表示不限制数量。
func (c *Collection) Find(filter bson.M, limit int) ([]bson.M, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpFind)

	matcher, err := c.engine.compileFilterWithCache(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	docs, _, err := c.scanMatchingFilter(filter, matcher, limit)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	return docs, nil
}

// FindOne 返回首个满足条件的文档；无匹配时返回 (nil, nil)。
func (c *Collection) FindOne(filter bson.M) (bson.M, error) {
	docs, err := c.Find(filter, 1)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, nil
	}
	return docs[0], nil
}

// SortField 表示单个排序字段及其方向。
type SortField struct {
	Field string // 排序字段名（支持点号嵌套路径）
	Order int    // 排序方向：1 表示升序，-1 表示降序
}

// FindWithSort 返回满足过滤条件的文档，并按指定字段排序。
//
// 参数说明：
//   - filter: 查询过滤条件（bson.M），空文档表示匹配所有文档
//   - sortFields: 排序规则列表，按顺序作为多级排序键；
//     每个字段的 Order 为 1（升序）或 -1（降序）
//   - limit: 返回文档数量上限，<=0 表示不限制
//
// 返回值：
//   - []bson.M: 排序后的文档列表
//   - error: 过滤条件非法或存储扫描出错时返回
//
// 设计思路：
//   - 先扫描并匹配全部文档（不截断），再进行稳定排序，最后按 limit 截断，
//     以保证 “排序 + 限制” 的语义正确（先排序后取前 N 条）；
//   - 使用 sort.SliceStable 保证相等元素的相对顺序稳定；
//   - 排序时逐个比较排序字段，复用 query.CompareValues 的 BSON 类型排序规则。
func (c *Collection) FindWithSort(filter bson.M, sortFields []SortField, limit int) ([]bson.M, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpFind)

	// 校验排序方向合法性。
	for _, sf := range sortFields {
		if sf.Order != 1 && sf.Order != -1 {
			c.engine.metrics.IncError()
			return nil, errs.Newf(errs.CodeBadValue, "非法的排序方向 %d，仅支持 1（升序）或 -1（降序）", sf.Order)
		}
	}

	matcher, err := c.engine.compileFilterWithCache(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	// 排序场景下必须先取全量结果（limit=0），排序后再截断。
	docs, _, err := c.scanMatching(matcher, 0)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}

	// 执行多级稳定排序。
	sortDocuments(docs, sortFields)

	// 排序后按 limit 截断。
	if limit > 0 && len(docs) > limit {
		docs = docs[:limit]
	}
	return docs, nil
}

// sortDocuments 对文档切片按 sortFields 定义的多级排序键进行稳定排序（就地修改）。
//
// 排序逻辑：
//   - 依次比较每个排序字段，遇到不相等即根据方向返回结果；
//   - 全部排序字段都相等时，保持原有相对顺序（稳定排序）；
//   - 缺失字段视为 nil，nil 在 BSON 排序中序号最小（排在最前）。
func sortDocuments(docs []bson.M, sortFields []SortField) {
	if len(sortFields) == 0 {
		return
	}
	sort.SliceStable(docs, func(i, j int) bool {
		return compareDocs(docs[i], docs[j], sortFields) < 0
	})
}

// compareDocs 按多级排序键比较两个文档：返回 <0 表示 a 应排在 b 前，
// >0 表示应排在其后，0 表示在所有排序键上均相等。
// 缺失字段视为 nil，nil 在 BSON 排序中序号最小（排在最前）。
// 内存排序与外部归并排序共用此函数，保证两种路径结果一致。
func compareDocs(a, b bson.M, sortFields []SortField) int {
	for _, sf := range sortFields {
		cmp := query.CompareValues(a[sf.Field], b[sf.Field])
		if cmp == 0 {
			continue
		}
		if sf.Order == 1 {
			return cmp
		}
		return -cmp // 降序取反
	}
	return 0
}

// FindOptions 承载 find 查询的完整可选参数，统一 filter/sort/skip/limit/projection。
//
// 各字段语义：
//   - Filter:     过滤条件（bson.M），nil 或空文档表示匹配全部；
//   - Sort:       多级排序键，nil 表示不排序（按存储扫描顺序）；
//   - Skip:       跳过前 N 条结果（在排序之后、limit 之前应用），<=0 表示不跳过；
//   - Limit:      返回文档数量上限，<=0 表示不限制；
//   - Projection: 字段投影规格，nil 或空表示返回完整文档。
type FindOptions struct {
	Filter     bson.M
	Sort       []SortField
	Skip       int
	Limit      int
	Projection bson.M
}

// FindWith 是统一的查询入口，支持过滤 + 排序 + 跳过 + 限制 + 投影的组合。
//
// 执行顺序遵循 MongoDB 语义：先匹配过滤条件，再排序，随后应用 skip/limit 分页，
// 最后对返回文档做字段投影。当同时指定 skip/limit 与 sort 时，必须先取全量结果
// 排序后再分页，故内部扫描不提前截断。
func (c *Collection) FindWith(opts FindOptions) ([]bson.M, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpFind)

	// 校验排序方向合法性。
	for _, sf := range opts.Sort {
		if sf.Order != 1 && sf.Order != -1 {
			c.engine.metrics.IncError()
			return nil, errs.Newf(errs.CodeBadValue, "非法的排序方向 %d，仅支持 1（升序）或 -1（降序）", sf.Order)
		}
	}

	proj, err := compileProjection(opts.Projection)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}

	matcher, err := c.engine.compileFilterWithCache(opts.Filter)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}

	// 有排序或分页（skip>0）时必须先取全量，之后再排序、分页。
	scanLimit := opts.Limit
	if len(opts.Sort) > 0 || opts.Skip > 0 {
		scanLimit = 0
	}
	docs, ordered, err := c.scanForFind(opts.Filter, matcher, opts.Sort, scanLimit)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}

	// sort 免排序：索引顺序已满足请求排序时跳过内存排序；否则回退稳定排序。
	if !ordered {
		sortDocuments(docs, opts.Sort)
	}
	docs = applySkipLimit(docs, opts.Skip, opts.Limit)

	// 投影：逐个文档裁剪字段。
	if proj != nil {
		for i, d := range docs {
			docs[i] = proj.apply(d)
		}
	}
	return docs, nil
}

// applySkipLimit 对文档切片先跳过 skip 条、再截取 limit 条。
// skip 超过结果集大小时返回空切片；limit<=0 表示不限制。
func applySkipLimit(docs []bson.M, skip, limit int) []bson.M {
	if skip > 0 {
		if skip >= len(docs) {
			return docs[:0]
		}
		docs = docs[skip:]
	}
	if limit > 0 && len(docs) > limit {
		docs = docs[:limit]
	}
	return docs
}

// Count 返回满足条件的文档数量。
//
// 性能设计：此前 Count 通过 Find(filter,0) 物化全部匹配文档再取 len，会为每条匹配
// 文档分配并保留在切片中直到函数返回，造成不必要的内存峰值与 GC 压力。现改为
// count-only 扫描：命中匹配即计数，不保留文档，显著降低内存分配。
//   - 空过滤（{}）：直接统计集合内文档数，无需编译匹配器；
//   - _id 等值：走主键直取快路径（O(1)）；
//   - 其它：全表扫描 + 谓词计数（仅解码、不物化结果切片）。
func (c *Collection) Count(filter bson.M) (int, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpFind)

	// _id 主键直取快路径：命中则计数 1，否则 0。
	if key, ok := c.idFastPathKey(filter); ok {
		if _, gerr := c.engine.store.Get(key); gerr == nil {
			return 1, nil
		}
		return 0, nil
	}

	matcher, err := c.engine.compileFilterWithCache(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}

	// 尝试走二级索引：命中索引时只需对候选主键计数（复核过滤）。
	plan := c.engine.indexes.selectPlan(c.namespace, filter, nil)
	if plan.kind != planNone {
		count := 0
		for _, key := range plan.keys {
			raw, gerr := c.engine.store.Get(key)
			if gerr != nil {
				continue
			}
			var doc bson.M
			if err := bson.Unmarshal(raw, &doc); err != nil {
				return 0, errs.Wrap(err, errs.CodeInternalError, "文档反序列化失败")
			}
			if matcher.Match(doc) {
				count++
			}
		}
		return count, nil
	}

	// 回退全表扫描：仅计数，不物化文档切片。
	return c.countMatching(matcher)
}

// countMatching 遍历集合内所有文档，统计满足匹配器的文档数（不物化结果）。
//
// 该路径为只读匹配：在启用文档解码缓存时，通过 docCache 复用已解码的共享文档，
// 省去重复 bson.Unmarshal。matcher.Match 只读文档，故复用共享实例是安全的。
func (c *Collection) countMatching(matcher *query.Matcher) (int, error) {
	prefix := c.prefix()
	count := 0
	err := c.engine.store.Scan(func(kv storage.KeyValue) error {
		if !bytes.HasPrefix(kv.Key, prefix) {
			return nil
		}
		doc, derr := c.decodeForMatch(string(kv.Key), kv.Value)
		if derr != nil {
			return errs.Wrap(derr, errs.CodeInternalError, "文档反序列化失败")
		}
		if matcher.Match(doc) {
			count++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// decodeForMatch 将存储原始字节解码为只读匹配用的文档。
// 启用文档解码缓存时优先复用缓存的解码结果（命中校验原始字节一致）；否则直接解码。
// 返回的文档仅供只读匹配使用，调用方不得修改。
func (c *Collection) decodeForMatch(key string, raw []byte) (bson.M, error) {
	if c.engine.docCache != nil {
		return c.engine.docCache.GetOrDecode(key, raw)
	}
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// UpdateMany 更新所有满足过滤条件的文档，返回被修改的文档数。
func (c *Collection) UpdateMany(filter, update bson.M) (int, error) {
	return c.update(filter, update, false)
}

// UpdateOne 更新首个满足条件的文档，返回被修改的文档数（0 或 1）。
func (c *Collection) UpdateOne(filter, update bson.M) (int, error) {
	return c.update(filter, update, true)
}

// update 是更新的内部实现，onlyOne 为 true 时最多更新一条。
func (c *Collection) update(filter, update bson.M, onlyOne bool) (int, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpUpdate)

	// 从节点只读：拒绝客户端直接写入。
	if err := c.engine.checkWritable(); err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}

	matcher, err := c.engine.compileFilterWithCache(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}
	limit := 0
	if onlyOne {
		limit = 1
	}
	docs, keys, err := c.scanMatchingFilter(filter, matcher, limit)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}

	modified := 0
	for i, doc := range docs {
		// 更新前深拷贝原文档，供二级索引移除旧值。
		oldDoc := deepCopyDoc(doc)
		// 应用更新操作符，得到新文档。
		if err := applyUpdate(doc, update); err != nil {
			c.engine.metrics.IncError()
			return modified, err
		}
		raw, err := bson.Marshal(doc)
		if err != nil {
			c.engine.metrics.IncError()
			return modified, errs.Wrap(err, errs.CodeInternalError, "更新后文档序列化失败")
		}
		if err := c.engine.checkDocSize(len(raw)); err != nil {
			c.engine.metrics.IncError()
			return modified, err
		}
		// _id 不变，key 不变，直接覆盖写入。
		if err := c.engine.store.Put(keys[i], raw); err != nil {
			c.engine.metrics.IncError()
			return modified, err
		}
		// 文档已更新：使解码缓存对应条目失效，及时释放陈旧解码结果。
		if c.engine.docCache != nil {
			c.engine.docCache.Invalidate(string(keys[i]))
		}
		// 维护二级索引：移除旧值、加入新值。
		c.engine.indexes.onUpdate(c.namespace, oldDoc, doc, string(keys[i]))
		// 记录变更事件（供变更流/复制消费）。
		c.engine.recordOplog(opUpdate, c.namespace, deepCopyDoc(doc))
		modified++
	}
	return modified, nil
}

// applyUpdate 将更新文档应用到目标文档。
// 支持 $set / $unset / $inc；若更新文档不含操作符，则视为整体替换（保留 _id）。
func applyUpdate(doc, update bson.M) error {
	hasOp := false
	for k := range update {
		if len(k) > 0 && k[0] == '$' {
			hasOp = true
			break
		}
	}

	// 无操作符：整体替换文档内容，但保留原 _id。
	if !hasOp {
		id := doc["_id"]
		for k := range doc {
			delete(doc, k)
		}
		for k, v := range update {
			doc[k] = v
		}
		doc["_id"] = id
		return nil
	}

	// 逐个应用更新操作符。
	for op, arg := range update {
		fields, ok := asBSONM(arg)
		if !ok {
			return errs.Newf(errs.CodeBadValue, "%s 的参数必须是文档", op)
		}
		if err := applyUpdateOperator(doc, op, fields); err != nil {
			return err
		}
	}
	return nil
}

// applyUpdateOperator 应用单个更新操作符。
// 支持的更新操作符：
//   - $set: 设置字段值
//   - $unset: 删除字段
//   - $inc: 数值自增
//   - $mul: 数值相乘
//   - $min/$max: 取较小/较大值
//   - $rename: 字段重命名
//   - $push: 向数组字段尾部追加元素
//   - $pull: 从数组中移除匹配的元素
//   - $pop: 移除数组首/尾元素
//   - $addToSet: 仅当元素不存在时向数组追加
func applyUpdateOperator(doc bson.M, op string, fields bson.M) error {
	switch op {
	case "$set":
		for k, v := range fields {
			doc[k] = v
		}
	case "$unset":
		for k := range fields {
			delete(doc, k)
		}
	case "$inc":
		for k, v := range fields {
			if err := incField(doc, k, v); err != nil {
				return err
			}
		}
	case "$push":
		// $push: 向指定字段的数组末尾追加一个元素。
		// 若字段不存在，则创建只含该元素的数组。
		// 若字段存在但不是数组，返回类型错误。
		for k, v := range fields {
			if err := pushToArray(doc, k, v); err != nil {
				return err
			}
		}
	case "$pull":
		// $pull: 从数组中移除所有等于指定值的元素。
		// 若字段不存在或不是数组，不报错也不做任何操作（MongoDB 语义）。
		for k, v := range fields {
			pullFromArray(doc, k, v)
		}
	case "$addToSet":
		// $addToSet: 仅当元素不存在于数组时追加，保证数组元素唯一。
		// 若字段不存在，则创建只含该元素的数组。
		// 若字段存在但不是数组，返回类型错误。
		for k, v := range fields {
			if err := addToSetArray(doc, k, v); err != nil {
				return err
			}
		}
	case "$mul":
		// $mul: 将字段值乘以给定数字。字段不存在时按 0 处理（结果为 0）。
		for k, v := range fields {
			if err := mulField(doc, k, v); err != nil {
				return err
			}
		}
	case "$min":
		// $min: 仅当给定值小于当前值时更新；字段不存在时直接设置。
		for k, v := range fields {
			applyMinMax(doc, k, v, true)
		}
	case "$max":
		// $max: 仅当给定值大于当前值时更新；字段不存在时直接设置。
		for k, v := range fields {
			applyMinMax(doc, k, v, false)
		}
	case "$rename":
		// $rename: 将字段重命名。值为新字段名（字符串）。
		for k, v := range fields {
			if err := renameField(doc, k, v); err != nil {
				return err
			}
		}
	case "$pop":
		// $pop: 从数组移除首元素（值为 -1）或尾元素（值为 1）。
		for k, v := range fields {
			if err := popFromArray(doc, k, v); err != nil {
				return err
			}
		}
	default:
		return errs.Newf(errs.CodeBadValue, "不支持的更新操作符: %s", op)
	}
	return nil
}

// mulField 将文档字段值乘以 factor。字段不存在时结果为 0（MongoDB 语义）。
func mulField(doc bson.M, key string, factor any) error {
	f, ok := toNumber(factor)
	if !ok {
		return errs.Newf(errs.CodeTypeMismatch, "$mul 的乘数必须是数字: %s", key)
	}
	cur, exists := doc[key]
	if !exists {
		doc[key] = float64(0)
		return nil
	}
	c, ok := toNumber(cur)
	if !ok {
		return errs.Newf(errs.CodeTypeMismatch, "$mul 目标字段不是数字: %s", key)
	}
	doc[key] = c * f
	return nil
}

// applyMinMax 实现 $min/$max：wantMin 为 true 时取较小值，否则取较大值。
// 字段不存在时直接设置为给定值；比较复用 BSON 排序规则。
func applyMinMax(doc bson.M, key string, val any, wantMin bool) {
	cur, exists := doc[key]
	if !exists {
		doc[key] = val
		return
	}
	cmp := query.CompareValues(val, cur)
	if (wantMin && cmp < 0) || (!wantMin && cmp > 0) {
		doc[key] = val
	}
}

// renameField 将 oldKey 字段重命名为 newName（值必须是字符串）。
// 源字段不存在时不做任何操作（MongoDB 语义）。
func renameField(doc bson.M, oldKey string, newName any) error {
	name, ok := newName.(string)
	if !ok || name == "" {
		return errs.Newf(errs.CodeBadValue, "$rename 的目标字段名必须是非空字符串: %s", oldKey)
	}
	v, exists := doc[oldKey]
	if !exists {
		return nil
	}
	delete(doc, oldKey)
	doc[name] = v
	return nil
}

// popFromArray 从数组字段移除一个元素：dir=-1 移除首元素，dir=1 移除尾元素。
// 字段不存在时不做操作；字段存在但非数组返回类型错误。
func popFromArray(doc bson.M, key string, dir any) error {
	d := intFromAny(dir)
	if d != 1 && d != -1 {
		return errs.Newf(errs.CodeBadValue, "$pop 的值必须是 1 或 -1: %s", key)
	}
	existing, exists := doc[key]
	if !exists {
		return nil
	}
	arr, ok := toSlice(existing)
	if !ok {
		return errs.Newf(errs.CodeTypeMismatch, "$pop 目标字段不是数组: %s", key)
	}
	if len(arr) == 0 {
		return nil
	}
	if d == -1 {
		doc[key] = arr[1:]
	} else {
		doc[key] = arr[:len(arr)-1]
	}
	return nil
}

// incField 对文档字段执行数值自增。字段不存在时以 delta 初始化。
func incField(doc bson.M, key string, delta any) error {
	d, ok := toNumber(delta)
	if !ok {
		return errs.Newf(errs.CodeTypeMismatch, "$inc 的增量必须是数字: %s", key)
	}
	cur, exists := doc[key]
	if !exists {
		doc[key] = d
		return nil
	}
	c, ok := toNumber(cur)
	if !ok {
		return errs.Newf(errs.CodeTypeMismatch, "$inc 目标字段不是数字: %s", key)
	}
	doc[key] = c + d
	return nil
}

// toNumber 将常见数字类型转换为 float64。委托 bsonutil 统一实现，避免重复。
func toNumber(v any) (float64, bool) {
	return bsonutil.ToFloat(v)
}

// ---- 数组更新操作符辅助函数 ----

// toSlice 将各种数组表示统一转换为 []any（支持 []any、bson.A）。
// 委托 bsonutil 统一实现，避免重复。
func toSlice(v any) ([]any, bool) {
	return bsonutil.ToSlice(v)
}

// valuesEqual 判断两个值是否相等，供数组操作符比较使用。
// 目前支持标量类型的直接比较（==），复杂类型（文档/数组）仅做浅层比较。
func valuesEqual(a, b any) bool {
	switch va := a.(type) {
	case string:
		if vb, ok := b.(string); ok {
			return va == vb
		}
	case int:
		if vb, ok := b.(int); ok {
			return va == vb
		}
		return valuesEqual(float64(va), b)
	case int32:
		if vb, ok := b.(int32); ok {
			return va == vb
		}
		return valuesEqual(float64(va), b)
	case int64:
		if vb, ok := b.(int64); ok {
			return va == vb
		}
		return valuesEqual(float64(va), b)
	case float64:
		if vb, ok := b.(float64); ok {
			return va == vb
		}
		// 跨数值类型比较：统一以 float64 为基准。
		if vi, ok := b.(int); ok {
			return va == float64(vi)
		}
		if vi32, ok := b.(int32); ok {
			return va == float64(vi32)
		}
		if vi64, ok := b.(int64); ok {
			return va == float64(vi64)
		}
	case bool:
		if vb, ok := b.(bool); ok {
			return va == vb
		}
	}
	return false
}

// pushToArray 向文档指定字段的数组末尾追加一个元素。
//
// 参数说明：
//   - doc: 目标文档，函数会就地修改该文档
//   - field: 目标字段名
//   - value: 要追加的元素值
//
// 行为规则：
//   - 若字段不存在，则创建仅含 value 的数组
//   - 若字段存在且是数组，在末尾追加 value
//   - 若字段存在但不是数组，返回 CodeBadValue 错误
func pushToArray(doc bson.M, field string, value any) error {
	existing, exists := doc[field]
	if !exists {
		// 字段不存在：创建新数组。
		doc[field] = []any{value}
		return nil
	}
	arr, ok := toSlice(existing)
	if !ok {
		return errs.Newf(errs.CodeTypeMismatch, "$push 目标字段不是数组: %s", field)
	}
	doc[field] = append(arr, value)
	return nil
}

// pullFromArray 从数组字段中移除所有等于指定值的元素。
//
// 参数说明：
//   - doc: 目标文档，函数会就地修改该文档
//   - field: 目标字段名
//   - value: 要移除的元素值（使用 valuesEqual 比较）
//
// 行为规则：
//   - 若字段不存在或不是数组，不做任何操作（MongoDB 幂等语义）
//   - 移除所有等于 value 的元素（不是只移除第一个）
//   - 若移除后数组为空，字段保留为一个空数组
func pullFromArray(doc bson.M, field string, value any) {
	existing, exists := doc[field]
	if !exists {
		return
	}
	arr, ok := toSlice(existing)
	if !ok {
		return
	}
	// 新建切片，仅保留不等于 value 的元素。
	result := make([]any, 0, len(arr))
	for _, item := range arr {
		if !valuesEqual(item, value) {
			result = append(result, item)
		}
	}
	doc[field] = result
}

// addToSetArray 仅当元素不存在于数组中时追加。
//
// 参数说明：
//   - doc: 目标文档，函数会就地修改该文档
//   - field: 目标字段名
//   - value: 要追加的元素值
//
// 行为规则：
//   - 若字段不存在，则创建仅含 value 的数组
//   - 若字段存在且是数组，仅在 value 不存在于数组中时追加
//   - 若字段存在但不是数组，返回 CodeTypeMismatch 错误
func addToSetArray(doc bson.M, field string, value any) error {
	existing, exists := doc[field]
	if !exists {
		doc[field] = []any{value}
		return nil
	}
	arr, ok := toSlice(existing)
	if !ok {
		return errs.Newf(errs.CodeTypeMismatch, "$addToSet 目标字段不是数组: %s", field)
	}
	// 检查 value 是否已存在于数组中。
	for _, item := range arr {
		if valuesEqual(item, value) {
			return nil // 已存在，不做任何操作
		}
	}
	// 不存在则追加。
	doc[field] = append(arr, value)
	return nil
}

// DeleteMany 删除所有满足条件的文档，返回删除数量。
func (c *Collection) DeleteMany(filter bson.M) (int, error) {
	return c.delete(filter, false)
}

// DeleteOne 删除首个满足条件的文档，返回删除数量（0 或 1）。
func (c *Collection) DeleteOne(filter bson.M) (int, error) {
	return c.delete(filter, true)
}

// delete 是删除的内部实现，onlyOne 为 true 时最多删除一条。
func (c *Collection) delete(filter bson.M, onlyOne bool) (int, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpDelete)

	// 从节点只读：拒绝客户端直接写入。
	if err := c.engine.checkWritable(); err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}

	matcher, err := c.engine.compileFilterWithCache(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}
	limit := 0
	if onlyOne {
		limit = 1
	}
	docs, keys, err := c.scanMatchingFilter(filter, matcher, limit)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}

	deleted := 0
	for i, key := range keys {
		if err := c.engine.store.Delete(key); err != nil {
			c.engine.metrics.IncError()
			return deleted, err
		}
		// 文档已删除：使解码缓存对应条目失效。
		if c.engine.docCache != nil {
			c.engine.docCache.Invalidate(string(key))
		}
		// 维护二级索引：从索引中移除被删文档。
		c.engine.indexes.onDelete(c.namespace, docs[i], string(key))
		// 记录变更事件（供变更流/复制消费）。
		c.engine.recordOplog(opDelete, c.namespace, deepCopyDoc(docs[i]))
		deleted++
	}
	return deleted, nil
}
