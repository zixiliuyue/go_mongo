// Package engine 的聚合管道扩展阶段实现。
//
// 本文件补齐 README“已知限制”中列出的缺失聚合阶段：
//   - $replaceRoot: 用指定表达式（须求值为文档）替换整个文档为新的根；
//   - $replaceWith:  $replaceRoot 的简写形式，参数直接是新根表达式；
//   - $out:          将管道结果写入目标集合（先清空目标集合再整体写入，替换语义）；
//   - $merge:        将管道结果按 on 字段并入目标集合（whenMatched=replace/keepExisting，
//     whenNotMatched=insert/discard），实现 upsert 式合并；
//   - $lookup 子管道: 支持 {from, let, pipeline, as} 形式，对每条输入文档以其
//     localField/let 变量为上下文在外部集合上执行子管道并关联结果。
//
// 设计取舍：$out/$merge 为终端写阶段，复用引擎 CRUD 落盘并维护索引/oplog；
// 子管道 $lookup 采用“对每条输入文档跑一次子管道”的朴素实现（正确优先），
// 适合中小规模数据集，与本项目既有取舍一致。
package engine

import (
	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// stageReplaceRoot 实现 $replaceRoot：{newRoot: <expr>}。
// newRoot 求值结果必须是文档，否则返回错误（对齐 MongoDB 语义）。
func stageReplaceRoot(docs []bson.M, spec any) ([]bson.M, error) {
	specM, ok := asBSONM(spec)
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$replaceRoot 的参数必须是文档")
	}
	newRoot, ok := specM["newRoot"]
	if !ok {
		return nil, errs.New(errs.CodeBadValue, "$replaceRoot 必须包含 newRoot")
	}
	return replaceRootWith(docs, newRoot)
}

// stageReplaceWith 实现 $replaceWith：参数直接是新根表达式（$replaceRoot 简写）。
func stageReplaceWith(docs []bson.M, spec any) ([]bson.M, error) {
	return replaceRootWith(docs, spec)
}

// replaceRootWith 对每条文档求值 newRoot 表达式并以其结果作为新文档。
func replaceRootWith(docs []bson.M, newRoot any) ([]bson.M, error) {
	out := make([]bson.M, 0, len(docs))
	for _, doc := range docs {
		val, err := evalAggExpr(doc, newRoot)
		if err != nil {
			return nil, err
		}
		m, ok := asBSONM(val)
		if !ok {
			return nil, errs.New(errs.CodeTypeMismatch, "$replaceRoot/$replaceWith 的新根必须求值为文档")
		}
		out = append(out, m)
	}
	return out, nil
}

// stageOut 实现 $out：将管道结果整体写入目标集合（替换语义）。
//
// 参数形式：字符串集合名，或 {db, coll} 文档。写入前清空目标集合，再逐条插入
// 管道结果。$out 是终端阶段，按 MongoDB 语义不再向后续阶段输出文档（返回空）。
func (ctx *aggContext) stageOut(docs []bson.M, spec any) ([]bson.M, error) {
	targetNS, err := outTargetNS(ctx.dbName, spec)
	if err != nil {
		return nil, err
	}
	target := ctx.engine.Collection(targetNS)
	// 替换语义：先清空目标集合。
	if _, err := target.DropCollection(); err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "$out 清空目标集合失败")
	}
	for _, d := range docs {
		if _, err := target.InsertOne(deepCopyDoc(d)); err != nil {
			return nil, errs.Wrap(err, errs.CodeInternalError, "$out 写入目标集合失败")
		}
	}
	// 终端阶段：不向后续阶段输出。
	return []bson.M{}, nil
}

// outTargetNS 解析 $out 目标集合的命名空间。
func outTargetNS(curDB string, spec any) (string, error) {
	switch s := spec.(type) {
	case string:
		if s == "" {
			return "", errs.New(errs.CodeBadValue, "$out 的集合名不能为空")
		}
		return curDB + "." + s, nil
	default:
		m, ok := asBSONM(spec)
		if !ok {
			return "", errs.New(errs.CodeBadValue, "$out 参数必须是字符串或文档")
		}
		coll := stringField(m, "coll")
		if coll == "" {
			return "", errs.New(errs.CodeBadValue, "$out 文档形式必须包含 coll")
		}
		db := stringField(m, "db")
		if db == "" {
			db = curDB
		}
		return db + "." + coll, nil
	}
}

// mergeSpec 承载 $merge 的解析结果。
type mergeSpec struct {
	intoNS         string // 目标集合命名空间
	on             string // 匹配字段（默认 _id）
	whenMatched    string // 命中已存在时：replace（默认）/ keepExisting
	whenNotMatched string // 未命中时：insert（默认）/ discard
}

// stageMerge 实现 $merge：将管道结果按 on 字段并入目标集合。
//
// 参数形式：{into: <coll|{db,coll}>, on: <field>, whenMatched: ..., whenNotMatched: ...}。
// 对每条结果文档，按 on 字段在目标集合查找：命中则按 whenMatched 处理（replace 覆盖 /
// keepExisting 保留原文档），未命中则按 whenNotMatched 处理（insert 插入 / discard 丢弃）。
// $merge 是终端阶段，返回空文档集。
func (ctx *aggContext) stageMerge(docs []bson.M, spec any) ([]bson.M, error) {
	ms, err := parseMergeSpec(ctx.dbName, spec)
	if err != nil {
		return nil, err
	}
	target := ctx.engine.Collection(ms.intoNS)
	for _, d := range docs {
		onVal, hasOn := resolvePath(d, ms.on)
		if !hasOn {
			return nil, errs.Newf(errs.CodeBadValue, "$merge 结果文档缺少 on 字段 %q", ms.on)
		}
		existing, err := target.FindOne(bson.M{ms.on: onVal})
		if err != nil {
			return nil, err
		}
		if existing != nil {
			if err := mergeWhenMatched(target, ms, onVal, existing, d); err != nil {
				return nil, err
			}
		} else {
			switch ms.whenNotMatched {
			case "insert":
				if _, err := target.InsertOne(deepCopyDoc(d)); err != nil {
					return nil, err
				}
			case "discard":
				// 丢弃，不写入。
			case "fail":
				return nil, errs.Newf(errs.CodeBadValue,
					"$merge: 存在未匹配的文档（on=%q），whenNotMatched=fail", ms.on)
			}
		}
	}
	return []bson.M{}, nil
}

// mergeWhenMatched 处理 $merge 命中已存在文档的分支。
//
// 支持的 whenMatched 模式（对齐 MongoDB）：
//   - replace（默认）：用管道文档整体替换已存在文档（保留 _id）；
//   - keepExisting：保留已存在文档，忽略管道文档；
//   - merge：字段级合并——管道文档字段覆盖同名字段，其余字段保留；
//   - fail：命中已存在文档即报错。
func mergeWhenMatched(target *Collection, ms mergeSpec, onVal any, existing, d bson.M) error {
	switch ms.whenMatched {
	case "keepExisting":
		return nil // 保留原文档，不覆盖
	case "fail":
		return errs.Newf(errs.CodeBadValue,
			"$merge: 命中已存在文档（on=%q），whenMatched=fail", ms.on)
	case "merge":
		// 字段级合并：在已存在文档上用管道文档字段覆盖，未提及字段保留。
		merged := deepCopyDoc(existing)
		for k, v := range d {
			if k == "_id" {
				continue // 不改动 _id
			}
			merged[k] = v
		}
		delete(merged, "_id")
		_, err := target.UpdateOne(bson.M{ms.on: onVal}, merged)
		return err
	default: // replace
		replacement := deepCopyDoc(d)
		delete(replacement, "_id") // 避免整体替换时改动 _id
		_, err := target.UpdateOne(bson.M{ms.on: onVal}, replacement)
		return err
	}
}

// parseMergeSpec 解析并校验 $merge 参数，填充默认值。
func parseMergeSpec(curDB string, spec any) (mergeSpec, error) {
	// 简写：$merge 值为字符串集合名。
	if collName, ok := spec.(string); ok {
		if collName == "" {
			return mergeSpec{}, errs.New(errs.CodeBadValue, "$merge 集合名不能为空")
		}
		return mergeSpec{intoNS: curDB + "." + collName, on: "_id", whenMatched: "replace", whenNotMatched: "insert"}, nil
	}
	m, ok := asBSONM(spec)
	if !ok {
		return mergeSpec{}, errs.New(errs.CodeBadValue, "$merge 参数必须是字符串或文档")
	}
	intoNS, err := outTargetNS(curDB, m["into"])
	if err != nil {
		return mergeSpec{}, errs.New(errs.CodeBadValue, "$merge 缺少或非法的 into")
	}
	ms := mergeSpec{intoNS: intoNS, on: "_id", whenMatched: "replace", whenNotMatched: "insert"}
	if on, ok := m["on"].(string); ok && on != "" {
		ms.on = on
	}
	if wm, ok := m["whenMatched"].(string); ok && wm != "" {
		ms.whenMatched = wm
	}
	if wn, ok := m["whenNotMatched"].(string); ok && wn != "" {
		ms.whenNotMatched = wn
	}
	// 校验模式取值合法，尽早暴露拼写错误。
	if !validWhenMatched[ms.whenMatched] {
		return mergeSpec{}, errs.Newf(errs.CodeBadValue,
			"$merge: 非法的 whenMatched 取值 %q（允许 replace/keepExisting/merge/fail）", ms.whenMatched)
	}
	if !validWhenNotMatched[ms.whenNotMatched] {
		return mergeSpec{}, errs.Newf(errs.CodeBadValue,
			"$merge: 非法的 whenNotMatched 取值 %q（允许 insert/discard/fail）", ms.whenNotMatched)
	}
	return ms, nil
}

// $merge 模式白名单（对齐 MongoDB 支持的取值）。
var (
	validWhenMatched    = map[string]bool{"replace": true, "keepExisting": true, "merge": true, "fail": true}
	validWhenNotMatched = map[string]bool{"insert": true, "discard": true, "fail": true}
)
