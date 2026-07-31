// Package engine 的聚合扩展阶段测试。
//
// 覆盖：$replaceRoot / $replaceWith 替换根、$out 写入并替换目标集合、
// $merge 的 insert/replace/keepExisting/discard 分支、$lookup 子管道形式与 let 变量绑定。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// newAggTestEngine 打开临时存储并返回引擎。
func newAggTestEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(store, nil)
}

// TestStageReplaceRoot 验证 $replaceRoot 用子文档替换整个根。
func TestStageReplaceRoot(t *testing.T) {
	coll := newAggTestEngine(t).Collection("test.c")
	coll.InsertOne(bson.M{"_id": 1, "info": bson.M{"name": "alice", "age": 30}})
	out, err := coll.Aggregate([]bson.M{
		{"$replaceRoot": bson.M{"newRoot": "$info"}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(out) != 1 || out[0]["name"] != "alice" {
		t.Fatalf("$replaceRoot 结果异常: %v", out)
	}
	if _, ok := out[0]["info"]; ok {
		t.Fatal("$replaceRoot 后不应保留原顶层字段")
	}
}

// TestStageReplaceWith 验证 $replaceWith 简写形式。
func TestStageReplaceWith(t *testing.T) {
	coll := newAggTestEngine(t).Collection("test.c")
	coll.InsertOne(bson.M{"_id": 1, "sub": bson.M{"x": 1}})
	out, err := coll.Aggregate([]bson.M{{"$replaceWith": "$sub"}})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	if len(out) != 1 || intFromAny(out[0]["x"]) != 1 {
		t.Fatalf("$replaceWith 结果异常: %v", out)
	}
}

// TestStageReplaceRootNonDoc 验证新根非文档时报错。
func TestStageReplaceRootNonDoc(t *testing.T) {
	coll := newAggTestEngine(t).Collection("test.c")
	coll.InsertOne(bson.M{"_id": 1, "v": 5})
	if _, err := coll.Aggregate([]bson.M{{"$replaceWith": "$v"}}); err == nil {
		t.Fatal("新根非文档应报错")
	}
}

// TestStageOut 验证 $out 将结果写入目标集合（替换语义）。
func TestStageOut(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "v": 1})
	src.InsertOne(bson.M{"_id": 2, "v": 2})

	// 目标集合预置一条旧数据，验证 $out 会先清空。
	eng.Collection("test.dst").InsertOne(bson.M{"_id": 99, "old": true})

	out, err := src.Aggregate([]bson.M{{"$out": "dst"}})
	if err != nil {
		t.Fatalf("$out 失败: %v", err)
	}
	if len(out) != 0 {
		t.Fatal("$out 是终端阶段，应返回空")
	}
	dstDocs, _ := eng.Collection("test.dst").Find(bson.M{}, 0)
	if len(dstDocs) != 2 {
		t.Fatalf("$out 后目标集合应为 2 条（旧数据被清空），实际 %d", len(dstDocs))
	}
}

// TestStageMergeInsertAndReplace 验证 $merge 的 insert 与 replace 分支。
func TestStageMergeInsertAndReplace(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "v": 100})
	src.InsertOne(bson.M{"_id": 2, "v": 200})

	dst := eng.Collection("test.dst")
	dst.InsertOne(bson.M{"_id": 1, "v": 1}) // 将被 replace

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "on": "_id"}}}); err != nil {
		t.Fatalf("$merge 失败: %v", err)
	}
	// _id=1 被替换为 v=100，_id=2 被插入。
	d1, _ := dst.FindOne(bson.M{"_id": 1})
	if intFromAny(d1["v"]) != 100 {
		t.Fatalf("_id=1 应被替换为 v=100，实际 %v", d1["v"])
	}
	d2, _ := dst.FindOne(bson.M{"_id": 2})
	if d2 == nil || intFromAny(d2["v"]) != 200 {
		t.Fatalf("_id=2 应被插入 v=200，实际 %v", d2)
	}
}

// TestStageMergeKeepExisting 验证 whenMatched=keepExisting 保留原文档。
func TestStageMergeKeepExisting(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "v": 100})
	dst := eng.Collection("test.dst")
	dst.InsertOne(bson.M{"_id": 1, "v": 1})

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "whenMatched": "keepExisting"}}}); err != nil {
		t.Fatalf("$merge 失败: %v", err)
	}
	d1, _ := dst.FindOne(bson.M{"_id": 1})
	if intFromAny(d1["v"]) != 1 {
		t.Fatalf("keepExisting 应保留原值 v=1，实际 %v", d1["v"])
	}
}

// TestStageMergeDiscardNotMatched 验证 whenNotMatched=discard 丢弃未命中文档。
func TestStageMergeDiscardNotMatched(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 42, "v": 1})
	dst := eng.Collection("test.dst")

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "whenNotMatched": "discard"}}}); err != nil {
		t.Fatalf("$merge 失败: %v", err)
	}
	if docs, _ := dst.Find(bson.M{}, 0); len(docs) != 0 {
		t.Fatalf("discard 应丢弃未命中文档，实际写入 %d 条", len(docs))
	}
}

// TestStageMergeFieldMerge 验证 whenMatched=merge 的字段级合并（覆盖同名字段、保留其余字段）。
func TestStageMergeFieldMerge(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "v": 100, "extra": "new"})
	dst := eng.Collection("test.dst")
	dst.InsertOne(bson.M{"_id": 1, "v": 1, "keep": "old"})

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "whenMatched": "merge"}}}); err != nil {
		t.Fatalf("$merge 失败: %v", err)
	}
	d1, _ := dst.FindOne(bson.M{"_id": 1})
	if intFromAny(d1["v"]) != 100 {
		t.Fatalf("merge 应用源覆盖 v=100，实际 %v", d1["v"])
	}
	if d1["keep"] != "old" {
		t.Fatalf("merge 应保留目标已有字段 keep=old，实际 %v", d1["keep"])
	}
	if d1["extra"] != "new" {
		t.Fatalf("merge 应带入源新字段 extra=new，实际 %v", d1["extra"])
	}
}

// TestStageMergeWhenMatchedFail 验证 whenMatched=fail 命中已存在文档时报错。
func TestStageMergeWhenMatchedFail(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "v": 100})
	dst := eng.Collection("test.dst")
	dst.InsertOne(bson.M{"_id": 1, "v": 1})

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "whenMatched": "fail"}}}); err == nil {
		t.Fatal("whenMatched=fail 命中已存在文档应报错")
	}
}

// TestStageMergeWhenNotMatchedFail 验证 whenNotMatched=fail 未命中时报错。
func TestStageMergeWhenNotMatchedFail(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 99, "v": 1})

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "whenNotMatched": "fail"}}}); err == nil {
		t.Fatal("whenNotMatched=fail 未命中文档应报错")
	}
}

// TestStageMergeInvalidMode 验证非法的 whenMatched/whenNotMatched 取值被拒绝。
func TestStageMergeInvalidMode(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "v": 1})

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "whenMatched": "bogus"}}}); err == nil {
		t.Fatal("非法 whenMatched 应报错")
	}
	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "whenNotMatched": "bogus"}}}); err == nil {
		t.Fatal("非法 whenNotMatched 应报错")
	}
}

// TestStageMergeOnCustomField 验证按非 _id 的 on 字段并入。
func TestStageMergeOnCustomField(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "sku": "A", "qty": 10})
	dst := eng.Collection("test.dst")
	dst.InsertOne(bson.M{"_id": 100, "sku": "A", "qty": 1})

	if _, err := src.Aggregate([]bson.M{{"$merge": bson.M{"into": "dst", "on": "sku", "whenMatched": "merge"}}}); err != nil {
		t.Fatalf("$merge 失败: %v", err)
	}
	d, _ := dst.FindOne(bson.M{"sku": "A"})
	if intFromAny(d["qty"]) != 10 {
		t.Fatalf("按 sku 合并后 qty 应为 10，实际 %v", d["qty"])
	}
}

// TestStageLookupPipeline 验证 $lookup 子管道形式与 let 变量绑定。
func TestStageLookupPipeline(t *testing.T) {
	eng := newAggTestEngine(t)
	orders := eng.Collection("test.orders")
	orders.InsertOne(bson.M{"_id": 1, "item": "x", "qty": 5})

	inventory := eng.Collection("test.inventory")
	inventory.InsertOne(bson.M{"_id": "a", "sku": "x", "stock": 100})
	inventory.InsertOne(bson.M{"_id": "b", "sku": "y", "stock": 50})

	out, err := orders.Aggregate([]bson.M{
		{"$lookup": bson.M{
			"from": "inventory",
			"let":  bson.M{"orderItem": "$item"},
			"pipeline": bson.A{
				bson.M{"$match": bson.M{"sku": "$$orderItem"}},
			},
			"as": "matched",
		}},
	})
	if err != nil {
		t.Fatalf("$lookup 子管道失败: %v", err)
	}
	matched, ok := out[0]["matched"].(bson.A)
	if !ok || len(matched) != 1 {
		t.Fatalf("子管道应关联到 1 条库存，实际: %v", out[0]["matched"])
	}
	m := matched[0].(bson.M)
	if m["sku"] != "x" {
		t.Fatalf("关联结果 sku 应为 x，实际 %v", m["sku"])
	}
}

// TestStageOutMergeDocForm 覆盖 $out/$merge 的 {db,coll} 文档形式与 $merge 字符串简写。
func TestStageOutMergeDocForm(t *testing.T) {
	eng := newAggTestEngine(t)
	src := eng.Collection("test.src")
	src.InsertOne(bson.M{"_id": 1, "v": 1})

	// $out 文档形式 {db, coll}。
	if _, err := src.Aggregate([]bson.M{{"$out": bson.M{"db": "test", "coll": "dst1"}}}); err != nil {
		t.Fatalf("$out 文档形式失败: %v", err)
	}
	if docs, _ := eng.Collection("test.dst1").Find(bson.M{}, 0); len(docs) != 1 {
		t.Fatalf("$out 文档形式应写入 1 条，实际 %d", len(docs))
	}

	// $merge 字符串简写形式。
	if _, err := src.Aggregate([]bson.M{{"$merge": "dst2"}}); err != nil {
		t.Fatalf("$merge 字符串形式失败: %v", err)
	}
	if docs, _ := eng.Collection("test.dst2").Find(bson.M{}, 0); len(docs) != 1 {
		t.Fatalf("$merge 字符串形式应写入 1 条，实际 %d", len(docs))
	}
}

// TestOutTargetNSErrors 覆盖 outTargetNS 的错误分支。
func TestOutTargetNSErrors(t *testing.T) {
	if _, err := outTargetNS("test", ""); err == nil {
		t.Fatal("空集合名应报错")
	}
	if _, err := outTargetNS("test", 123); err == nil {
		t.Fatal("非字符串/文档参数应报错")
	}
	if _, err := outTargetNS("test", bson.M{"db": "x"}); err == nil {
		t.Fatal("缺少 coll 应报错")
	}
	// 文档形式缺 db 时应回退当前库。
	ns, err := outTargetNS("cur", bson.M{"coll": "c"})
	if err != nil || ns != "cur.c" {
		t.Fatalf("缺 db 应回退当前库: ns=%s err=%v", ns, err)
	}
}

// TestBindPipelineVars 直接覆盖变量绑定辅助函数。
func TestBindPipelineVars(t *testing.T) {
	stages := []bson.M{{"$match": bson.M{"a": "$$v", "b": bson.A{"$$v", "lit"}}}}
	bound := bindPipelineVars(stages, map[string]any{"v": 7})
	match := bound[0]["$match"].(bson.M)
	if match["a"] != 7 {
		t.Fatalf("$$v 应被替换为 7，实际 %v", match["a"])
	}
	arr := match["b"].(bson.A)
	if arr[0] != 7 || arr[1] != "lit" {
		t.Fatalf("数组内变量替换异常: %v", arr)
	}
}
