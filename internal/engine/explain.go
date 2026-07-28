// Package engine 的查询计划解释（explain）能力。
//
// explain 不真正返回结果文档，而是说明查询“将如何被执行”：
// 是走了二级索引（IXSCAN，按候选主键定位），还是退化为全集合扫描（COLLSCAN）。
// 这是本项目作为“可验证的学习型数据库内核”的关键差异化能力——让使用者能
// 直观确认二级索引是否被命中，以及扫描/返回的文档规模。
package engine

import (
	"bytes"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/query"
	"github.com/gomongo/godb/internal/storage"
)

// 查询计划阶段名，语义对齐 MongoDB explain 的 stage 命名。
const (
	// StageCollScan 表示全集合扫描（无可用索引）。
	StageCollScan = "COLLSCAN"
	// StageIXScan 表示命中二级索引，按候选主键定位。
	StageIXScan = "IXSCAN"
)

// QueryPlan 描述一次查询的执行计划与执行统计，供 explain 命令组装响应。
type QueryPlan struct {
	Stage        string     // 执行阶段：COLLSCAN / IXSCAN
	PlanKind     string     // 命中方式：EQ / IN / RANGE / SORT（仅 IXSCAN 有效）
	IndexName    string     // 命中的索引名（仅 IXSCAN 有效）
	IndexKeys    []IndexKey // 命中的索引字段定义（仅 IXSCAN 有效）
	KeysExamined int        // 索引候选主键数（IXSCAN 命中桶内的 key 数量）
	DocsExamined int        // 实际读取并复核的文档数
	NReturned    int        // 通过过滤条件后返回的文档数
	SortInMemory bool       // 是否需要内存排序（false 表示 sort 由索引顺序满足，免排序）
	ExecMicros   int64      // 执行耗时（微秒）
}

// planKindName 将内部 planKind 映射为 explain 展示用的可读名称。
func planKindName(k planKind) string {
	switch k {
	case planEquality:
		return "EQ"
	case planIn:
		return "IN"
	case planRange:
		return "RANGE"
	case planSort:
		return "SORT"
	default:
		return ""
	}
}

// Explain 分析给定过滤条件的查询执行计划，返回 QueryPlan。
//
// 它复用与 Find 相同的索引选择逻辑（索引选择器）：命中等值/$in/范围/sort 索引则为
// IXSCAN 并统计候选主键数；否则为 COLLSCAN 全表扫描。
// 无论走哪条路径，都会以 matcher 复核过滤条件以得到准确的 nReturned。
func (c *Collection) Explain(filter bson.M) (*QueryPlan, error) {
	return c.ExplainWithSort(filter, nil)
}

// ExplainWithSort 在 Explain 基础上考虑排序：当排序键可由索引顺序满足时，
// 报告 SortInMemory=false（免排序）。
func (c *Collection) ExplainWithSort(filter bson.M, sortFields []SortField) (*QueryPlan, error) {
	start := time.Now()
	c.engine.metrics.IncOp(metrics.OpFind)

	matcher, err := compileFilter(filter)
	if err != nil {
		c.engine.metrics.IncError()
		return nil, err
	}

	plan := &QueryPlan{SortInMemory: len(sortFields) > 0}
	sel := c.engine.indexes.selectPlan(c.namespace, filter, sortFields)
	if sel.kind != planNone {
		plan.Stage = StageIXScan
		plan.PlanKind = planKindName(sel.kind)
		plan.IndexName = sel.indexName
		plan.IndexKeys = sel.indexKeys
		plan.KeysExamined = len(sel.keys)
		// 若索引顺序满足排序，则无需内存排序。
		if sel.ordered && sortSatisfiedByIndex(sortFields, sel.indexKeys) {
			plan.SortInMemory = false
		}
		if err := c.explainIXScan(sel.keys, matcher, plan); err != nil {
			c.engine.metrics.IncError()
			return nil, err
		}
	} else {
		plan.Stage = StageCollScan
		if err := c.explainCollScan(matcher, plan); err != nil {
			c.engine.metrics.IncError()
			return nil, err
		}
	}

	plan.ExecMicros = time.Since(start).Microseconds()
	c.engine.metrics.Observe(time.Since(start))
	return plan, nil
}

// explainIXScan 沿索引候选主键逐一定位文档并复核，统计 docsExamined / nReturned。
func (c *Collection) explainIXScan(candidateKeys [][]byte, matcher *query.Matcher, plan *QueryPlan) error {
	for _, key := range candidateKeys {
		raw, gerr := c.engine.store.Get(key)
		if gerr != nil {
			// 候选主键可能因并发删除失效，跳过（与 scanMatchingFilter 一致）。
			continue
		}
		plan.DocsExamined++
		var doc bson.M
		if err := bson.Unmarshal(raw, &doc); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "explain 文档反序列化失败")
		}
		if matcher.Match(doc) {
			plan.NReturned++
		}
	}
	return nil
}

// explainCollScan 遍历集合全部文档并复核，统计 docsExamined / nReturned。
func (c *Collection) explainCollScan(matcher *query.Matcher, plan *QueryPlan) error {
	prefix := c.prefix()
	return c.engine.store.Scan(func(kv storage.KeyValue) error {
		if !bytes.HasPrefix(kv.Key, prefix) {
			return nil
		}
		plan.DocsExamined++
		var doc bson.M
		if err := bson.Unmarshal(kv.Value, &doc); err != nil {
			return errs.Wrap(err, errs.CodeInternalError, "explain 文档反序列化失败")
		}
		if matcher.Match(doc) {
			plan.NReturned++
		}
		return nil
	})
}
