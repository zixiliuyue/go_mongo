// Package engine 的聚合 $unwind 与 $lookup 阶段实现。
//
// $unwind 将某个数组字段展开：数组的每个元素生成一条独立文档，其余字段原样复制。
// $lookup 与同库另一集合做等值关联（left outer join），匹配到的外部文档以数组
// 形式写入指定的输出字段。
package engine

import (
	"strings"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// unwindSpec 承载 $unwind 的解析结果。
type unwindSpec struct {
	path                       string // 数组字段路径（去掉前导 $）
	preserveNullAndEmptyArrays bool   // 为空/缺失/非数组时是否保留原文档
}

// stageUnwind 实现 $unwind 阶段。
//
// 支持两种参数形式：
//   - 简写字符串："$field"
//   - 文档形式：{path: "$field", preserveNullAndEmptyArrays: <bool>}
//
// 行为规则（对齐 MongoDB）：
//   - 字段是数组：每个元素生成一条文档，该字段替换为对应元素；
//   - 空数组 / 字段缺失 / 值为 null：默认丢弃该文档，
//     preserveNullAndEmptyArrays=true 时保留（字段被移除或置为原值）；
//   - 字段是非数组标量：等价于单元素数组，直接保留该文档。
func stageUnwind(docs []bson.M, spec any) ([]bson.M, error) {
	us, err := parseUnwindSpec(spec)
	if err != nil {
		return nil, err
	}

	out := make([]bson.M, 0, len(docs))
	for _, doc := range docs {
		val, found := resolvePath(doc, us.path)

		// 字段缺失或为 null。
		if !found || val == nil {
			if us.preserveNullAndEmptyArrays {
				out = append(out, doc)
			}
			continue
		}

		arr, isArr := toSlice(val)
		if !isArr {
			// 非数组标量：整条文档原样保留。
			out = append(out, doc)
			continue
		}

		// 空数组。
		if len(arr) == 0 {
			if us.preserveNullAndEmptyArrays {
				// 保留时移除该字段（元素为空，无值可填）。
				clone := deepCopyDoc(doc)
				unsetPath(clone, us.path)
				out = append(out, clone)
			}
			continue
		}

		// 非空数组：逐元素展开为独立文档。
		for _, elem := range arr {
			clone := deepCopyDoc(doc)
			setPath(clone, us.path, elem)
			out = append(out, clone)
		}
	}
	return out, nil
}

// parseUnwindSpec 解析 $unwind 的参数。
func parseUnwindSpec(spec any) (unwindSpec, error) {
	switch s := spec.(type) {
	case string:
		ref, ok := parseFieldRef(s)
		if !ok {
			return unwindSpec{}, errs.New(errs.CodeBadValue, "$unwind 的字段路径必须以 $ 开头")
		}
		return unwindSpec{path: ref}, nil
	default:
		m, ok := asBSONM(spec)
		if !ok {
			return unwindSpec{}, errs.New(errs.CodeBadValue, "$unwind 参数必须是字符串或文档")
		}
		pathVal, ok := m["path"].(string)
		if !ok {
			return unwindSpec{}, errs.New(errs.CodeBadValue, "$unwind 文档形式必须包含字符串 path")
		}
		ref, ok := parseFieldRef(pathVal)
		if !ok {
			return unwindSpec{}, errs.New(errs.CodeBadValue, "$unwind 的 path 必须以 $ 开头")
		}
		preserve, _ := m["preserveNullAndEmptyArrays"].(bool)
		return unwindSpec{path: ref, preserveNullAndEmptyArrays: preserve}, nil
	}
}

// lookupSpec 承载 $lookup 的解析结果。
type lookupSpec struct {
	from         string // 关联集合名（同库）
	localField   string // 本地匹配字段
	foreignField string // 外部匹配字段
	as           string // 输出字段名（存放匹配到的外部文档数组）
}

// stageLookup 实现 $lookup 阶段（等值 left outer join）。
//
// 参数形式：{from, localField, foreignField, as}。
// 对每条输入文档，取其 localField 值，在 from 集合中查找 foreignField 等于该值
// 的全部文档，以数组写入 as 字段；无匹配时 as 为空数组。
func (ctx *aggContext) stageLookup(docs []bson.M, spec any) ([]bson.M, error) {
	// 子管道形式：{from, let, pipeline, as}。存在 pipeline 键时走子管道实现。
	if m, ok := asBSONM(spec); ok {
		if _, hasPipe := m["pipeline"]; hasPipe {
			return ctx.stageLookupPipeline(docs, m)
		}
	}

	ls, err := parseLookupSpec(spec)
	if err != nil {
		return nil, err
	}

	// 加载外部集合全部文档一次，按 foreignField 建立值 -> 文档列表的索引，
	// 使多条输入文档的关联从 O(n*m) 降为 O(n+m)。
	foreignNS := ctx.dbName + "." + ls.from
	foreignColl := ctx.engine.Collection(foreignNS)
	foreignDocs, err := foreignColl.Find(bson.M{}, 0)
	if err != nil {
		return nil, errs.Wrap(err, errs.CodeInternalError, "$lookup 读取关联集合失败")
	}
	foreignIndex := buildForeignIndex(foreignDocs, ls.foreignField)

	out := make([]bson.M, len(docs))
	for i, doc := range docs {
		clone := deepCopyDoc(doc)
		localVal, _ := resolvePath(doc, ls.localField)
		matched := foreignIndex[foreignKeyString(localVal)]
		// 复制匹配结果，避免多条输入共享同一底层切片。
		matchedCopy := make(bson.A, len(matched))
		for j, m := range matched {
			matchedCopy[j] = m
		}
		clone[ls.as] = matchedCopy
		out[i] = clone
	}
	return out, nil
}

// buildForeignIndex 按 foreignField 的值对外部文档建立哈希索引。
// 字段缺失的外部文档不参与匹配（不进入索引）。
func buildForeignIndex(foreignDocs []bson.M, foreignField string) map[string][]bson.M {
	idx := make(map[string][]bson.M, len(foreignDocs))
	for _, fd := range foreignDocs {
		fv, found := resolvePath(fd, foreignField)
		if !found {
			continue
		}
		k := foreignKeyString(fv)
		idx[k] = append(idx[k], fd)
	}
	return idx
}

// foreignKeyString 将关联键值编码为稳定字符串，供哈希索引比对。
// 使用 BSON 编码保证不同类型/值产生不同键，与查询层等值语义一致。
func foreignKeyString(v any) string {
	raw, err := bson.Marshal(bson.M{"k": v})
	if err != nil {
		return "\x00invalid"
	}
	return string(raw)
}

// parseLookupSpec 解析并校验 $lookup 参数。
func parseLookupSpec(spec any) (lookupSpec, error) {
	m, ok := asBSONM(spec)
	if !ok {
		return lookupSpec{}, errs.New(errs.CodeBadValue, "$lookup 参数必须是文档")
	}
	ls := lookupSpec{
		from:         stringField(m, "from"),
		localField:   stringField(m, "localField"),
		foreignField: stringField(m, "foreignField"),
		as:           stringField(m, "as"),
	}
	if ls.from == "" {
		return lookupSpec{}, errs.New(errs.CodeBadValue, "$lookup 缺少 from")
	}
	if ls.localField == "" {
		return lookupSpec{}, errs.New(errs.CodeBadValue, "$lookup 缺少 localField")
	}
	if ls.foreignField == "" {
		return lookupSpec{}, errs.New(errs.CodeBadValue, "$lookup 缺少 foreignField")
	}
	if ls.as == "" {
		return lookupSpec{}, errs.New(errs.CodeBadValue, "$lookup 缺少 as")
	}
	return ls, nil
}

// stringField 从文档中读取字符串字段，缺失或类型不符返回空串。
func stringField(m bson.M, key string) string {
	s, _ := m[key].(string)
	return s
}

// setPath 按点号路径在文档中写入值，按需创建中间层子文档。
// 若中间层存在但不是子文档，则用新子文档覆盖（对齐展开语义的写入需求）。
func setPath(doc bson.M, path string, value any) {
	parts := splitPath(path)
	cur := doc
	for i := 0; i < len(parts)-1; i++ {
		key := parts[i]
		sub, ok := cur[key].(bson.M)
		if !ok {
			sub = bson.M{}
			cur[key] = sub
		}
		cur = sub
	}
	cur[parts[len(parts)-1]] = value
}

// unsetPath 按点号路径删除文档中的字段；中间层缺失时静默返回。
func unsetPath(doc bson.M, path string) {
	parts := splitPath(path)
	cur := doc
	for i := 0; i < len(parts)-1; i++ {
		sub, ok := cur[parts[i]].(bson.M)
		if !ok {
			return
		}
		cur = sub
	}
	delete(cur, parts[len(parts)-1])
}

// splitPath 将点号路径拆分为逐段键名。
func splitPath(path string) []string {
	return strings.Split(path, ".")
}
