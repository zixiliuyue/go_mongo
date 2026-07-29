// Package engine 的 $lookup 子管道（sub-pipeline）实现。
//
// MongoDB 的 $lookup 子管道形式：
//
//	{ $lookup: { from, let: {v: <expr>}, pipeline: [...], as } }
//
// 语义：对每条输入文档，先按 let 求值出变量绑定（以输入文档为上下文），再在外部
// 集合 from 上执行 pipeline，pipeline 内可用 "$$v" 引用这些变量；匹配结果数组写入
// as 字段。本实现对每条输入文档执行一次子管道（正确优先的朴素实现）。
//
// let 变量注入方式：在执行子管道前，将 pipeline 中所有 "$$v" 引用递归替换为该输入
// 文档下 let 求值得到的字面量值，从而复用既有表达式/匹配引擎，无需引入系统变量框架。
package engine

import (
	"strings"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// stageLookupPipeline 实现 $lookup 的子管道形式。
func (ctx *aggContext) stageLookupPipeline(docs []bson.M, spec bson.M) ([]bson.M, error) {
	from := stringField(spec, "from")
	as := stringField(spec, "as")
	if from == "" || as == "" {
		return nil, errs.New(errs.CodeBadValue, "$lookup 子管道形式必须包含 from 与 as")
	}
	letSpec, _ := asBSONM(spec["let"])
	subPipeline, ok := toStagesSlice(spec["pipeline"])
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$lookup 的 pipeline 必须是数组")
	}

	foreignNS := ctx.dbName + "." + from
	foreignColl := ctx.engine.Collection(foreignNS)
	foreignDocs, err := foreignColl.Find(bson.M{}, 0)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "$lookup 读取关联集合失败")
	}

	out := make([]bson.M, len(docs))
	for i, doc := range docs {
		// 1) 以输入文档为上下文求值 let 变量。
		vars, err := evalLetVars(doc, letSpec)
		if err != nil {
			return nil, err
		}
		// 2) 将子管道中的 $$var 引用替换为字面量值。
		boundPipeline := bindPipelineVars(subPipeline, vars)
		// 3) 在外部集合文档上执行子管道。
		input := cloneDocs(foreignDocs)
		result := input
		for _, stage := range boundPipeline {
			result, err = ctx.applyStage(result, stage)
			if err != nil {
				return nil, err
			}
		}
		clone := deepCopyDoc(doc)
		arr := make(bson.A, len(result))
		for j, r := range result {
			arr[j] = r
		}
		clone[as] = arr
		out[i] = clone
	}
	return out, nil
}

// evalLetVars 以输入文档为上下文求值 let 规格中的每个变量表达式。
func evalLetVars(doc bson.M, letSpec bson.M) (map[string]any, error) {
	vars := make(map[string]any, len(letSpec))
	for name, expr := range letSpec {
		v, err := evalAggExpr(doc, expr)
		if err != nil {
			return nil, err
		}
		vars[name] = v
	}
	return vars, nil
}

// toStagesSlice 将 pipeline 参数转换为阶段文档切片，返回是否解析成功。
func toStagesSlice(v any) ([]bson.M, bool) {
	arr, ok := toSlice(v)
	if !ok {
		return nil, false
	}
	stages := make([]bson.M, 0, len(arr))
	for _, item := range arr {
		m, ok := asBSONM(item)
		if !ok {
			return nil, false
		}
		stages = append(stages, m)
	}
	return stages, true
}

// cloneDocs 深拷贝一组文档，避免子管道就地修改污染共享的外部集合快照。
func cloneDocs(docs []bson.M) []bson.M {
	out := make([]bson.M, len(docs))
	for i, d := range docs {
		out[i] = deepCopyDoc(d)
	}
	return out
}

// bindPipelineVars 递归地将子管道各阶段中的 "$$var" 引用替换为 vars 中的字面量值。
func bindPipelineVars(stages []bson.M, vars map[string]any) []bson.M {
	out := make([]bson.M, len(stages))
	for i, stage := range stages {
		out[i] = bindValue(stage, vars).(bson.M)
	}
	return out
}

// bindValue 递归遍历任意 BSON 值，将 "$$var" 字符串替换为变量值，其余原样保留。
func bindValue(v any, vars map[string]any) any {
	switch x := v.(type) {
	case bson.M:
		m := make(bson.M, len(x))
		for k, val := range x {
			m[k] = bindValue(val, vars)
		}
		return m
	case map[string]any:
		m := make(bson.M, len(x))
		for k, val := range x {
			m[k] = bindValue(val, vars)
		}
		return m
	case bson.D:
		m := make(bson.M, len(x))
		for _, e := range x {
			m[e.Key] = bindValue(e.Value, vars)
		}
		return m
	case bson.A:
		arr := make(bson.A, len(x))
		for i, e := range x {
			arr[i] = bindValue(e, vars)
		}
		return arr
	case []any:
		arr := make([]any, len(x))
		for i, e := range x {
			arr[i] = bindValue(e, vars)
		}
		return arr
	case string:
		if name, ok := parseVarRef(x); ok {
			if val, exists := vars[name]; exists {
				return val
			}
		}
		return x
	default:
		return v
	}
}

// parseVarRef 解析变量引用 "$$var" -> ("var", true)。
func parseVarRef(s string) (string, bool) {
	if strings.HasPrefix(s, "$$") && len(s) > 2 {
		return s[2:], true
	}
	return "", false
}
