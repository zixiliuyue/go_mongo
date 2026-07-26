// Package engine 的查询、更新与删除操作实现。
//
// 本文件在集合层实现 Find / UpdateOne / UpdateMany / DeleteOne / DeleteMany，
// 并实现 MongoDB 常用的更新操作符（$set / $unset / $inc）。
package engine

import (
	"time"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/metrics"
	"go.mongodb.org/mongo-driver/bson"
)

// Find 返回所有满足过滤条件的文档。limit<=0 表示不限制数量。
func (c *Collection) Find(filter bson.M, limit int) ([]bson.M, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpFind)

	matcher, err := compileFilter(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	docs, _, err := c.scanMatching(matcher, limit)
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

// Count 返回满足条件的文档数量。
func (c *Collection) Count(filter bson.M) (int, error) {
	docs, err := c.Find(filter, 0)
	if err != nil {
		return 0, err
	}
	return len(docs), nil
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

	matcher, err := compileFilter(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}
	limit := 0
	if onlyOne {
		limit = 1
	}
	docs, keys, err := c.scanMatching(matcher, limit)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}

	modified := 0
	for i, doc := range docs {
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
		// _id 不变，key 不变，直接覆盖写入。
		if err := c.engine.store.Put(keys[i], raw); err != nil {
			c.engine.metrics.IncError()
			return modified, err
		}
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
	default:
		return errs.Newf(errs.CodeBadValue, "不支持的更新操作符: %s", op)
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

// toNumber 将常见数字类型转换为 float64。
func toNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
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

	matcher, err := compileFilter(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}
	limit := 0
	if onlyOne {
		limit = 1
	}
	_, keys, err := c.scanMatching(matcher, limit)
	if err != nil {
		c.engine.metrics.IncError()
		return 0, err
	}

	deleted := 0
	for _, key := range keys {
		if err := c.engine.store.Delete(key); err != nil {
			c.engine.metrics.IncError()
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}
