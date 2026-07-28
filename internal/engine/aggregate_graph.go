// Package engine 的聚合增强阶段：$bucket / $facet / $graphLookup。
//
// 这三个阶段拓宽了分析型查询能力，语义对齐 MongoDB（简化版）：
//   - $bucket:      按一组升序边界 boundaries 将文档分入区间桶，对每桶做累加器聚合；
//   - $facet:       在同一输入文档集上并行执行多个子管道，各自输出结果数组，
//     便于一次遍历产出多维统计；
//   - $graphLookup: 从每条输入文档出发，沿 connectFromField -> connectToField 的
//     关系在目标集合中递归查找，把可达文档汇总到 as 数组。
package engine

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/query"
)

// ---------------- $bucket ----------------

// bucketSpec 承载 $bucket 的解析结果。
type bucketSpec struct {
	groupBy    any           // 分桶表达式（字段引用 "$field" 或常量）
	boundaries []any         // 升序边界值，形成 [b0,b1),[b1,b2),... 区间
	defaultKey any           // 落在所有区间之外的文档归入的桶键；nil 表示无默认桶（丢弃）
	hasDefault bool          // 是否设置了 default
	output     []accumulator // 每桶的输出累加器；为空时默认输出 {count: {$sum:1}}
}

// stageBucket 实现 $bucket 阶段。
func stageBucket(docs []bson.M, spec any) ([]bson.M, error) {
	bs, err := parseBucketSpec(spec)
	if err != nil {
		return nil, err
	}

	// 为每个区间（含可选 default 桶）建立累积状态，按边界顺序输出。
	order := make([]string, 0, len(bs.boundaries))
	buckets := make(map[string]*groupBucket)

	ensure := func(key any) *groupBucket {
		gk := groupKeyString(key)
		b, ok := buckets[gk]
		if !ok {
			b = &groupBucket{key: key, values: map[string]any{}, counts: map[string]int{}, seen: map[string]bool{}}
			buckets[gk] = b
			order = append(order, gk)
		}
		return b
	}

	for _, doc := range docs {
		v := evalExpr(doc, bs.groupBy)
		key, ok := bucketKeyFor(v, bs)
		if !ok {
			continue // 无匹配区间且未设置 default：丢弃该文档
		}
		b := ensure(key)
		for _, a := range bs.output {
			if err := accumulate(b, a, doc); err != nil {
				return nil, err
			}
		}
	}

	return buildGroupOutput(order, buckets, bs.output), nil
}

// bucketKeyFor 判定值 v 落入哪个桶：返回该桶的下界（作为 _id），或 default 桶键。
func bucketKeyFor(v any, bs bucketSpec) (any, bool) {
	// 落在 [boundaries[i], boundaries[i+1]) 区间：桶键为下界 boundaries[i]。
	for i := 0; i+1 < len(bs.boundaries); i++ {
		lo := bs.boundaries[i]
		hi := bs.boundaries[i+1]
		if query.CompareValues(v, lo) >= 0 && query.CompareValues(v, hi) < 0 {
			return lo, true
		}
	}
	if bs.hasDefault {
		return bs.defaultKey, true
	}
	return nil, false
}

// parseBucketSpec 解析并校验 $bucket 参数。
func parseBucketSpec(spec any) (bucketSpec, error) {
	m, ok := asBSONM(spec)
	if !ok {
		return bucketSpec{}, errs.New(errs.CodeBadValue, "$bucket 参数必须是文档")
	}
	groupBy, ok := m["groupBy"]
	if !ok {
		return bucketSpec{}, errs.New(errs.CodeBadValue, "$bucket 缺少 groupBy")
	}
	rawBounds, ok := toSlice(m["boundaries"])
	if !ok || len(rawBounds) < 2 {
		return bucketSpec{}, errs.New(errs.CodeBadValue, "$bucket 的 boundaries 必须是至少 2 个元素的数组")
	}
	bs := bucketSpec{groupBy: groupBy, boundaries: rawBounds}
	if def, ok := m["default"]; ok {
		bs.defaultKey = def
		bs.hasDefault = true
	}

	// 解析 output 累加器；缺省为 {count: {$sum: 1}}。
	if outVal, ok := m["output"]; ok {
		outM, ok := asBSONM(outVal)
		if !ok {
			return bucketSpec{}, errs.New(errs.CodeBadValue, "$bucket 的 output 必须是文档")
		}
		accums, err := parseAccumulators(outM) // 复用 $group 累加器解析（output 无 _id 字段）
		if err != nil {
			return bucketSpec{}, err
		}
		bs.output = accums
	} else {
		bs.output = []accumulator{{field: "count", op: "$sum", arg: 1}}
	}
	return bs, nil
}

// ---------------- $facet ----------------

// stageFacet 实现 $facet 阶段：在同一输入上并行执行多个子管道。
// 输出单条文档，每个字段对应一个子管道的结果数组。
func (ctx *aggContext) stageFacet(docs []bson.M, spec any) ([]bson.M, error) {
	m, ok := asBSONM(spec)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$facet 参数必须是文档")
	}
	if len(m) == 0 {
		return nil, errs.New(errs.CodeBadValue, "$facet 至少需要一个子管道")
	}

	result := bson.M{}
	for field, pipeVal := range m {
		subPipeline, err := toPipeline(pipeVal)
		if err != nil {
			return nil, errs.Newf(errs.CodeBadValue, "$facet 子管道 %s 非法: %v", field, err)
		}
		// 每个子管道独立地在输入副本上执行，互不影响。
		subDocs := copyDocs(docs)
		for _, stage := range subPipeline {
			subDocs, err = ctx.applyStage(subDocs, stage)
			if err != nil {
				return nil, err
			}
		}
		// 结果以数组写入对应字段。
		arr := make(bson.A, len(subDocs))
		for i, d := range subDocs {
			arr[i] = d
		}
		result[field] = arr
	}
	return []bson.M{result}, nil
}

// toPipeline 将 $facet 子管道值（数组）转换为 []bson.M 阶段列表。
func toPipeline(v any) ([]bson.M, error) {
	arr, ok := toSlice(v)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "子管道必须是数组")
	}
	pipeline := make([]bson.M, 0, len(arr))
	for _, item := range arr {
		stage, ok := asBSONM(item)
		if !ok {
			return nil, errs.New(errs.CodeBadValue, "子管道阶段必须是文档")
		}
		pipeline = append(pipeline, stage)
	}
	return pipeline, nil
}

// copyDocs 浅复制文档切片（元素共享底层文档，子管道只读或整体替换，不就地改写字段）。
func copyDocs(docs []bson.M) []bson.M {
	out := make([]bson.M, len(docs))
	copy(out, docs)
	return out
}

// ---------------- $graphLookup ----------------

// graphLookupSpec 承载 $graphLookup 的解析结果。
type graphLookupSpec struct {
	from             string // 目标集合（同库）
	startWith        any    // 起始值表达式（字段引用 "$field" 或常量）
	connectFromField string // 从当前文档取该字段值，作为下一轮查找的输入
	connectToField   string // 在目标集合中匹配该字段
	as               string // 汇总结果写入的数组字段
	maxDepth         int    // 最大递归深度；<0 表示不限制
	hasMaxDepth      bool
}

// stageGraphLookup 实现 $graphLookup 阶段（同库递归关联）。
//
// 对每条输入文档，从 startWith 求得的初始值集合出发，反复在 from 集合中查找
// connectToField 命中的文档；命中文档的 connectFromField 值成为下一轮的查找值，
// 直到无新文档或达到 maxDepth。所有可达文档去重后写入 as 数组。
func (ctx *aggContext) stageGraphLookup(docs []bson.M, spec any) ([]bson.M, error) {
	gs, err := parseGraphLookupSpec(spec)
	if err != nil {
		return nil, err
	}

	foreignNS := ctx.dbName + "." + gs.from
	foreignColl := ctx.engine.Collection(foreignNS)
	foreignDocs, err := foreignColl.Find(bson.M{}, 0)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "$graphLookup 读取目标集合失败")
	}
	// 按 connectToField 建立值 -> 文档列表索引，供每轮查找。
	toIndex := buildForeignIndex(foreignDocs, gs.connectToField)

	out := make([]bson.M, len(docs))
	for i, doc := range docs {
		clone := deepCopyDoc(doc)
		reached := ctx.graphTraverse(gs, doc, toIndex)
		arr := make(bson.A, len(reached))
		for j, r := range reached {
			arr[j] = r
		}
		clone[gs.as] = arr
		out[i] = clone
	}
	return out, nil
}

// graphTraverse 从单条起始文档出发做广度优先递归查找，返回去重后的可达文档。
func (ctx *aggContext) graphTraverse(gs graphLookupSpec, startDoc bson.M, toIndex map[string][]bson.M) []bson.M {
	// 初始查找值：startWith 求值结果（标量或数组均支持）。
	frontier := valueList(evalExpr(startDoc, gs.startWith))
	visited := make(map[string]bool) // 已加入结果的文档去重键（BSON 编码）
	var reached []bson.M

	depth := 0
	for len(frontier) > 0 {
		var next []any
		for _, val := range frontier {
			for _, fd := range toIndex[foreignKeyString(val)] {
				dk := foreignKeyString(fd)
				if visited[dk] {
					continue
				}
				visited[dk] = true
				reached = append(reached, fd)
				// 取该文档 connectFromField 值，作为下一轮查找输入。
				if fv, ok := resolvePath(fd, gs.connectFromField); ok {
					next = append(next, valueList(fv)...)
				}
			}
		}
		// 深度控制：maxDepth=N 表示最多再递归 N 轮（与 MongoDB 一致，0 表示仅直接命中）。
		if gs.hasMaxDepth && depth >= gs.maxDepth {
			break
		}
		frontier = next
		depth++
	}
	return reached
}

// valueList 将值规整为切片：数组展开为元素列表，标量包装为单元素列表，nil 返回空。
func valueList(v any) []any {
	if v == nil {
		return nil
	}
	if arr, ok := toSlice(v); ok {
		return arr
	}
	return []any{v}
}

// parseGraphLookupSpec 解析并校验 $graphLookup 参数。
func parseGraphLookupSpec(spec any) (graphLookupSpec, error) {
	m, ok := asBSONM(spec)
	if !ok {
		return graphLookupSpec{}, errs.New(errs.CodeBadValue, "$graphLookup 参数必须是文档")
	}
	gs := graphLookupSpec{
		from:             stringField(m, "from"),
		connectFromField: stringField(m, "connectFromField"),
		connectToField:   stringField(m, "connectToField"),
		as:               stringField(m, "as"),
	}
	gs.startWith = m["startWith"]
	if gs.from == "" || gs.connectFromField == "" || gs.connectToField == "" || gs.as == "" || gs.startWith == nil {
		return graphLookupSpec{}, errs.New(errs.CodeBadValue, "$graphLookup 需要 from/startWith/connectFromField/connectToField/as")
	}
	if md, ok := m["maxDepth"]; ok {
		gs.maxDepth = intFromAny(md)
		gs.hasMaxDepth = true
	}
	return gs, nil
}
