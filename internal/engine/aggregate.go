// Package engine 的聚合管道（aggregation pipeline）实现。
//
// 聚合管道将一组“阶段（stage）”按顺序作用于集合文档流，每个阶段消费上一阶段
// 的输出并产生新的文档序列。本实现覆盖常用阶段：
//   - $match:   按条件过滤文档（复用查询匹配引擎）
//   - $project: 字段投影（支持 1/0 包含排除，以及聚合表达式生成新字段）
//   - $sort:    多级排序（复用排序实现）
//   - $skip:    跳过前 N 条
//   - $limit:   限制输出 N 条
//   - $count:   统计文档数量，输出单个 {<name>: <count>} 文档
//   - $group:   按 _id 表达式分组聚合，支持 $sum/$avg/$min/$max/$first/$last/$push 累加器
//   - $unwind:  将数组字段展开为多条文档，保留其余字段
//   - $lookup:  与同库另一集合做等值关联，结果以数组写入指定字段
//   - $bucket:  按边界将文档分桶聚合
//   - $facet:   在同一输入上并行执行多个子管道，输出各自结果数组
//   - $graphLookup: 图式递归关联（同库），沿字段链迭代查找并汇总
//
// 设计上以文档切片在阶段间流转（内存执行）。适合中小规模数据集；
// $sort 在超过阈值时启用外部排序溢写（临时文件归并），避免大结果集撑爆内存。
package engine

import (
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/query"
)

// aggContext 承载聚合执行所需的上下文，使 $lookup 等阶段能访问引擎与当前数据库。
type aggContext struct {
	engine *Engine // 引擎实例，供 $lookup 访问其他集合
	dbName string  // 当前集合所属数据库名，用于解析 $lookup 的 from 集合命名空间
}

// Aggregate 在集合上执行聚合管道，返回最终阶段输出的文档列表。
//
// pipeline 为阶段文档列表，每个阶段是形如 {"$stage": <spec>} 的单键文档。
// 空管道等价于返回集合全部文档。
func (c *Collection) Aggregate(pipeline []bson.M) ([]bson.M, error) {
	start := time.Now()
	defer func() { c.engine.metrics.Observe(time.Since(start)) }()
	c.engine.metrics.IncOp(metrics.OpFind)

	// 载入集合全部文档作为管道输入。
	matcher, err := compileFilter(bson.M{})
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}
	docs, _, err := c.scanMatching(matcher, 0)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}

	// 从命名空间 "db.coll" 中解析当前数据库名，供 $lookup 定位同库集合。
	ctx := &aggContext{engine: c.engine, dbName: dbNameOf(c.namespace)}

	// 逐阶段执行：前一阶段输出作为后一阶段输入。
	for _, stage := range pipeline {
		docs, err = ctx.applyStage(docs, stage)
		if err != nil {
			c.engine.metrics.IncError()
			return nil, err
		}
	}
	return docs, nil
}

// dbNameOf 从命名空间 "db.coll" 中提取数据库名（首个 '.' 之前的部分）。
func dbNameOf(namespace string) string {
	if i := strings.IndexByte(namespace, '.'); i >= 0 {
		return namespace[:i]
	}
	return namespace
}

// applyStage 执行单个聚合阶段。stage 必须是恰含一个 $ 前缀键的文档。
func (ctx *aggContext) applyStage(docs []bson.M, stage bson.M) ([]bson.M, error) {
	if len(stage) != 1 {
		return nil, errs.New(errs.CodeBadValue, "每个聚合阶段必须恰好包含一个操作符")
	}

	var name string
	var spec any
	for k, v := range stage {
		name, spec = k, v
	}

	switch name {
	case "$match":
		return stageMatch(docs, spec)
	case "$project":
		return stageProject(docs, spec)
	case "$sort":
		return stageSort(docs, spec)
	case "$skip":
		return stageSkip(docs, spec)
	case "$limit":
		return stageLimit(docs, spec)
	case "$count":
		return stageCount(docs, spec)
	case "$group":
		return stageGroup(docs, spec)
	case "$unwind":
		return stageUnwind(docs, spec)
	case "$addFields", "$set":
		return stageAddFields(docs, spec)
	case "$lookup":
		return ctx.stageLookup(docs, spec)
	case "$bucket":
		return stageBucket(docs, spec)
	case "$facet":
		return ctx.stageFacet(docs, spec)
	case "$graphLookup":
		return ctx.stageGraphLookup(docs, spec)
	case "$replaceRoot":
		return stageReplaceRoot(docs, spec)
	case "$replaceWith":
		return stageReplaceWith(docs, spec)
	case "$out":
		return ctx.stageOut(docs, spec)
	case "$merge":
		return ctx.stageMerge(docs, spec)
	default:
		return nil, errs.Newf(errs.CodeBadValue, "不支持的聚合阶段: %s", name)
	}
}

// stageMatch 实现 $match：复用查询匹配引擎过滤文档。
func stageMatch(docs []bson.M, spec any) ([]bson.M, error) {
	filter, ok := asBSONM(spec)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$match 的参数必须是文档")
	}
	matcher, err := compileFilter(filter)
	if err != nil {
		return nil, err
	}
	out := make([]bson.M, 0, len(docs))
	for _, d := range docs {
		if matcher.Match(d) {
			out = append(out, d)
		}
	}
	return out, nil
}

// stageProject 实现 $project：支持两种模式。
//   - 纯包含/排除（值全为 1/0/true/false）：复用 compileProjection 做字段裁剪；
//   - 表达式投影（含 "$field" 引用、{$op: ...} 表达式或嵌套文档）：逐字段求值生成新文档。
//
// 判定规则：只要有任一字段的值不是布尔/数字（即出现表达式），即走表达式投影。
func stageProject(docs []bson.M, spec any) ([]bson.M, error) {
	specM, ok := asBSONM(spec)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$project 的参数必须是文档")
	}
	if len(specM) == 0 {
		return nil, errs.New(errs.CodeBadValue, "$project 规格不能为空")
	}

	// 表达式投影：存在非 1/0 值时启用。
	if isExpressionProjection(specM) {
		return stageProjectExpr(docs, specM)
	}

	// 纯包含/排除投影。
	proj, err := compileProjection(specM)
	if err != nil {
		return nil, err
	}
	if proj == nil {
		return docs, nil
	}
	out := make([]bson.M, len(docs))
	for i, d := range docs {
		out[i] = proj.apply(d)
	}
	return out, nil
}

// isExpressionProjection 判断投影规格是否包含表达式（非纯 1/0/true/false）。
func isExpressionProjection(spec bson.M) bool {
	for _, v := range spec {
		switch v.(type) {
		case bool, int, int32, int64, float64:
			// 纯包含/排除标记，继续检查其他字段。
		default:
			return true
		}
	}
	return false
}

// stageSort 实现 $sort：复用多级稳定排序；大结果集自动切换外部归并排序溢写。
func stageSort(docs []bson.M, spec any) ([]bson.M, error) {
	fields, err := sortFieldsFromSpec(spec)
	if err != nil {
		return nil, err
	}
	// 数据量超阈值时走外部排序溢写，避免大结果集撑爆内存。
	return sortMaybeSpill(docs, fields)
}

// sortFieldsFromSpec 将 $sort 规格解析为排序字段列表，保持 bson.D 的键顺序。
func sortFieldsFromSpec(spec any) ([]SortField, error) {
	var fields []SortField
	switch s := spec.(type) {
	case bson.D:
		for _, e := range s {
			order := intFromAny(e.Value)
			if order != 1 && order != -1 {
				return nil, errs.Newf(errs.CodeBadValue, "$sort 方向非法: %v", e.Value)
			}
			fields = append(fields, SortField{Field: e.Key, Order: order})
		}
	case bson.M:
		for k, v := range s {
			order := intFromAny(v)
			if order != 1 && order != -1 {
				return nil, errs.Newf(errs.CodeBadValue, "$sort 方向非法: %v", v)
			}
			fields = append(fields, SortField{Field: k, Order: order})
		}
	default:
		return nil, errs.New(errs.CodeBadValue, "$sort 的参数必须是文档")
	}
	return fields, nil
}

// stageSkip 实现 $skip：跳过前 N 条。
func stageSkip(docs []bson.M, spec any) ([]bson.M, error) {
	n := intFromAny(spec)
	if n < 0 {
		return nil, errs.New(errs.CodeBadValue, "$skip 的参数不能为负数")
	}
	if n >= len(docs) {
		return docs[:0], nil
	}
	return docs[n:], nil
}

// stageLimit 实现 $limit：限制输出 N 条。
func stageLimit(docs []bson.M, spec any) ([]bson.M, error) {
	n := intFromAny(spec)
	if n <= 0 {
		return nil, errs.New(errs.CodeBadValue, "$limit 的参数必须为正数")
	}
	if n >= len(docs) {
		return docs, nil
	}
	return docs[:n], nil
}

// stageCount 实现 $count：输出单个 {<name>: <count>} 文档。
func stageCount(docs []bson.M, spec any) ([]bson.M, error) {
	name, ok := spec.(string)
	if !ok || name == "" {
		return nil, errs.New(errs.CodeBadValue, "$count 的参数必须是非空字符串")
	}
	return []bson.M{{name: int32(len(docs))}}, nil
}

// intFromAny 将常见数字类型转换为 int，非数字返回 0。
func intFromAny(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

// resolvePath 复用查询层的点号路径取值，返回首个候选值与是否存在。
// 聚合表达式（$group 的 _id 与累加器字段引用）以此解析文档字段。
func resolvePath(doc bson.M, path string) (any, bool) {
	vals, ok := query.ResolveField(doc, path)
	if !ok || len(vals) == 0 {
		return nil, false
	}
	return vals[0], true
}
