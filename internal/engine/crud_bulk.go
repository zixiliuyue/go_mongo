// Package engine 的批量写操作 bulkWrite。
//
// bulkWrite 在单次调用中按顺序执行一组混合写操作，支持：
//
//	insertOne / updateOne / updateMany / deleteOne / deleteMany / replaceOne。
//
// 排序与失败语义（对齐 MongoDB，见 docs/API.md 偏差说明）：
//   - Ordered=true（默认）：按输入顺序逐条执行，遇到首个错误即停止，返回已完成的
//     结果与该错误（后续操作不执行）；
//   - Ordered=false：逐条执行，遇错记录到 WriteErrors 并继续，最终一并返回；
//   - 本实现不提供跨操作事务回滚（与项目“无事务”的已知限制一致）。
package engine

import (
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// BulkOpType 标识一种批量写操作类型。
type BulkOpType int

const (
	// BulkInsertOne 插入单个文档。
	BulkInsertOne BulkOpType = iota
	// BulkUpdateOne 更新首个匹配文档。
	BulkUpdateOne
	// BulkUpdateMany 更新全部匹配文档。
	BulkUpdateMany
	// BulkDeleteOne 删除首个匹配文档。
	BulkDeleteOne
	// BulkDeleteMany 删除全部匹配文档。
	BulkDeleteMany
	// BulkReplaceOne 用替换文档整体替换首个匹配文档。
	BulkReplaceOne
)

// BulkOp 描述单条批量写操作。不同类型使用不同字段：
//   - insertOne:   Document
//   - update*:     Filter + Update（+ 可选 Upsert）
//   - replaceOne:  Filter + Replacement（+ 可选 Upsert）
//   - delete*:     Filter
type BulkOp struct {
	Type        BulkOpType
	Document    bson.M // insertOne 的文档
	Filter      bson.M // update*/delete*/replaceOne 的匹配条件
	Update      bson.M // update* 的更新文档（操作符）
	Replacement bson.M // replaceOne 的替换文档
	Upsert      bool   // update*/replaceOne 未匹配时是否插入
}

// BulkWriteError 记录批量写中单条操作的失败信息。
type BulkWriteError struct {
	Index   int    // 失败操作在输入数组中的下标
	Code    int    // 错误码（errs.Code）
	Message string // 错误信息
}

// BulkWriteResult 汇总批量写的执行结果，字段命名对齐 MongoDB 响应。
type BulkWriteResult struct {
	InsertedCount int
	MatchedCount  int
	ModifiedCount int
	DeletedCount  int
	UpsertedCount int
	UpsertedIDs   map[int]any      // 下标 -> upsert 新文档 _id
	WriteErrors   []BulkWriteError // 无序模式下累积的错误
}

// BulkWrite 按顺序执行一组批量写操作。ordered=true 时遇错即停。
//
// 返回的 error 仅在 ordered=true 且发生错误时非 nil（携带首个错误）；
// ordered=false 时错误汇总在结果的 WriteErrors 中，error 为 nil。
func (c *Collection) BulkWrite(ops []BulkOp, ordered bool) (BulkWriteResult, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()

	res := BulkWriteResult{UpsertedIDs: make(map[int]any)}

	// 整个批次在写锁下串行执行，保证相对其他复合写的原子可见性。
	c.engine.writeMu.Lock()
	defer c.engine.writeMu.Unlock()

	for i, op := range ops {
		if err := c.applyBulkOp(op, i, &res); err != nil {
			c.engine.metrics.IncError()
			if ordered {
				// 有序模式：遇到首个错误立即停止并返回。
				return res, err
			}
			// 无序模式：记录错误后继续执行后续操作。
			res.WriteErrors = append(res.WriteErrors, BulkWriteError{
				Index:   i,
				Code:    int(errs.CodeOf(err)),
				Message: err.Error(),
			})
		}
	}
	return res, nil
}

// applyBulkOp 执行单条批量写操作并累加到结果中。
func (c *Collection) applyBulkOp(op BulkOp, index int, res *BulkWriteResult) error {
	switch op.Type {
	case BulkInsertOne:
		return c.bulkInsertOne(op, res)
	case BulkUpdateOne:
		return c.bulkUpdate(op, index, res, false)
	case BulkUpdateMany:
		return c.bulkUpdate(op, index, res, true)
	case BulkReplaceOne:
		return c.bulkReplace(op, index, res)
	case BulkDeleteOne:
		return c.bulkDelete(op, res, false)
	case BulkDeleteMany:
		return c.bulkDelete(op, res, true)
	default:
		return errs.Newf(errs.CodeBadValue, "不支持的批量写操作类型: %d", op.Type)
	}
}

// bulkInsertOne 处理 insertOne。
func (c *Collection) bulkInsertOne(op BulkOp, res *BulkWriteResult) error {
	if op.Document == nil {
		return errs.New(errs.CodeBadValue, "insertOne 缺少 document")
	}
	if _, err := c.insertLocked(deepCopyDoc(op.Document)); err != nil {
		return err
	}
	res.InsertedCount++
	return nil
}

// bulkUpdate 处理 updateOne / updateMany，支持 upsert。
func (c *Collection) bulkUpdate(op BulkOp, index int, res *BulkWriteResult, multi bool) error {
	if op.Update == nil {
		return errs.New(errs.CodeBadValue, "update 操作缺少 update 文档")
	}
	matcher, err := compileFilter(op.Filter)
	if err != nil {
		return err
	}
	limit := 1
	if multi {
		limit = 0
	}
	docs, keys, err := c.scanMatchingFilter(op.Filter, matcher, limit)
	if err != nil {
		return err
	}

	// 未匹配：按需 upsert。
	if len(docs) == 0 {
		if op.Upsert {
			return c.bulkUpsert(op.Filter, op.Update, index, res)
		}
		return nil
	}

	res.MatchedCount += len(docs)
	for i, doc := range docs {
		oldDoc := deepCopyDoc(doc)
		updated := deepCopyDoc(doc)
		if err := applyUpdate(updated, op.Update); err != nil {
			return err
		}
		if err := c.persistUpdated(keys[i], updated); err != nil {
			return err
		}
		c.engine.indexes.onUpdate(c.namespace, oldDoc, updated, string(keys[i]))
		res.ModifiedCount++
	}
	return nil
}

// bulkReplace 处理 replaceOne：整体替换首个匹配文档（保留 _id），支持 upsert。
func (c *Collection) bulkReplace(op BulkOp, index int, res *BulkWriteResult) error {
	if op.Replacement == nil {
		return errs.New(errs.CodeBadValue, "replaceOne 缺少 replacement")
	}
	// 替换文档不得包含更新操作符。
	if docHasOperatorKey(op.Replacement) {
		return errs.New(errs.CodeBadValue, "replaceOne 的替换文档不能包含更新操作符")
	}
	matcher, err := compileFilter(op.Filter)
	if err != nil {
		return err
	}
	docs, keys, err := c.scanMatchingFilter(op.Filter, matcher, 1)
	if err != nil {
		return err
	}

	if len(docs) == 0 {
		if op.Upsert {
			return c.bulkUpsert(op.Filter, op.Replacement, index, res)
		}
		return nil
	}

	res.MatchedCount++
	oldDoc := deepCopyDoc(docs[0])
	replaced := deepCopyDoc(op.Replacement)
	replaced["_id"] = oldDoc["_id"] // 保留原 _id
	if err := c.persistUpdated(keys[0], replaced); err != nil {
		return err
	}
	c.engine.indexes.onUpdate(c.namespace, oldDoc, replaced, string(keys[0]))
	res.ModifiedCount++
	return nil
}

// bulkUpsert 为 update*/replaceOne 的未匹配情形插入新文档并累加 upsert 结果。
func (c *Collection) bulkUpsert(filter, updateOrReplacement bson.M, index int, res *BulkWriteResult) error {
	newDoc, err := buildUpsertDoc(filter, updateOrReplacement)
	if err != nil {
		return err
	}
	id, err := c.insertLocked(newDoc)
	if err != nil {
		return err
	}
	res.UpsertedCount++
	res.UpsertedIDs[index] = id
	return nil
}

// docHasOperatorKey 判断文档是否包含以 $ 开头的键（用于校验替换文档）。
func docHasOperatorKey(m bson.M) bool {
	for k := range m {
		if len(k) > 0 && k[0] == '$' {
			return true
		}
	}
	return false
}

// bulkDelete 处理 deleteOne / deleteMany。
func (c *Collection) bulkDelete(op BulkOp, res *BulkWriteResult, multi bool) error {
	matcher, err := compileFilter(op.Filter)
	if err != nil {
		return err
	}
	limit := 1
	if multi {
		limit = 0
	}
	docs, keys, err := c.scanMatchingFilter(op.Filter, matcher, limit)
	if err != nil {
		return err
	}
	for i, key := range keys {
		if err := c.engine.store.Delete(key); err != nil {
			return err
		}
		c.engine.indexes.onDelete(c.namespace, docs[i], string(key))
		res.DeletedCount++
	}
	return nil
}
