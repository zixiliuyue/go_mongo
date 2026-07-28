// Package engine 的聚合扩展阶段（$unwind / $lookup / 表达式投影）单元测试与基准测试。
//
// 覆盖内容：
//   - $unwind：数组展开、空数组/缺失/非数组、preserveNullAndEmptyArrays、嵌套路径
//   - $lookup：等值关联、无匹配空数组、一对多、缺失字段
//   - 表达式 $project：字段引用、算术、字符串、比较、逻辑、$cond、$ifNull、$size、$literal、嵌套
//   - 阶段衔接：$unwind -> $group、$lookup -> $unwind -> $project
//   - 错误处理：非法参数、类型不匹配、除零、缺字段
//   - 基准测试：大数据量下的 $unwind / $lookup / 表达式投影
package engine

import (
	"fmt"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// newTestEngine 创建基于临时目录的引擎，供需要多集合（$lookup）的测试使用。
func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return New(store, nil)
}

// ---- $unwind 测试 ----

// TestUnwindBasic 验证数组展开为多条独立文档，保留其余字段。
func TestUnwindBasic(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "name": "a", "tags": bson.A{"go", "db", "kv"}})

	docs, err := c.Aggregate([]bson.M{{"$unwind": "$tags"}})
	if err != nil {
		t.Fatalf("$unwind 失败: %v", err)
	}
	if len(docs) != 3 {
		t.Fatalf("期望展开为 3 条, 实际 %d", len(docs))
	}
	// 每条应保留 name，且 tags 变为单个标量。
	got := map[string]bool{}
	for _, d := range docs {
		if d["name"] != "a" {
			t.Errorf("应保留 name 字段: %+v", d)
		}
		got[d["tags"].(string)] = true
	}
	for _, tag := range []string{"go", "db", "kv"} {
		if !got[tag] {
			t.Errorf("缺少展开元素 %s", tag)
		}
	}
}

// TestUnwindEmptyAndMissing 验证空数组/缺失字段默认丢弃、开启保留时保留。
func TestUnwindEmptyAndMissing(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "tags": bson.A{}})    // 空数组
	c.InsertOne(bson.M{"_id": 2})                      // 缺失
	c.InsertOne(bson.M{"_id": 3, "tags": bson.A{"x"}}) // 正常

	// 默认：空数组与缺失都丢弃，仅剩 _id=3。
	docs, err := c.Aggregate([]bson.M{{"$unwind": "$tags"}})
	if err != nil {
		t.Fatalf("$unwind 失败: %v", err)
	}
	if len(docs) != 1 || docs[0]["_id"] != int32(3) {
		t.Errorf("默认应仅保留有元素的文档: %+v", docs)
	}

	// preserveNullAndEmptyArrays：保留全部 3 条。
	docs2, err := c.Aggregate([]bson.M{
		{"$unwind": bson.M{"path": "$tags", "preserveNullAndEmptyArrays": true}},
	})
	if err != nil {
		t.Fatalf("$unwind 保留模式失败: %v", err)
	}
	if len(docs2) != 3 {
		t.Errorf("保留模式应输出 3 条, 实际 %d", len(docs2))
	}
}

// TestUnwindNonArray 验证非数组标量字段等价于单元素数组，原样保留。
func TestUnwindNonArray(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "tags": "solo"})
	docs, err := c.Aggregate([]bson.M{{"$unwind": "$tags"}})
	if err != nil {
		t.Fatalf("$unwind 失败: %v", err)
	}
	if len(docs) != 1 || docs[0]["tags"] != "solo" {
		t.Errorf("非数组字段应原样保留: %+v", docs)
	}
}

// TestUnwindNestedPath 验证嵌套路径展开正确写回嵌套字段。
func TestUnwindNestedPath(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "a": bson.M{"b": bson.A{1, 2}}})
	docs, err := c.Aggregate([]bson.M{{"$unwind": "$a.b"}})
	if err != nil {
		t.Fatalf("$unwind 嵌套失败: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("嵌套展开应为 2 条: %+v", docs)
	}
	sub, ok := docs[0]["a"].(bson.M)
	if !ok || sub["b"] == nil {
		t.Errorf("嵌套字段 a.b 应被写为标量: %+v", docs[0])
	}
}

// TestUnwindBadSpec 验证非法 $unwind 参数报错。
func TestUnwindBadSpec(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "tags": bson.A{1}})
	cases := []any{"tags" /*缺 $*/, 123 /*类型错*/, bson.M{"path": "tags"} /*path 缺 $*/, bson.M{"nopath": "$tags"}}
	for i, spec := range cases {
		if _, err := c.Aggregate([]bson.M{{"$unwind": spec}}); err == nil {
			t.Errorf("用例 %d 期望报错", i)
		}
	}
}

// ---- $lookup 测试 ----

// seedLookup 在同一引擎的同库下准备 orders 与 products 两个集合。
func seedLookup(t *testing.T) *Engine {
	t.Helper()
	eng := newTestEngine(t)
	orders := eng.Collection("shop.orders")
	orders.InsertOne(bson.M{"_id": 1, "sku": "A", "qty": 2})
	orders.InsertOne(bson.M{"_id": 2, "sku": "B", "qty": 1})
	orders.InsertOne(bson.M{"_id": 3, "sku": "Z", "qty": 5}) // 无匹配产品

	products := eng.Collection("shop.products")
	products.InsertOne(bson.M{"_id": 10, "code": "A", "name": "苹果"})
	products.InsertOne(bson.M{"_id": 11, "code": "A", "name": "青苹果"}) // 一对多
	products.InsertOne(bson.M{"_id": 12, "code": "B", "name": "香蕉"})
	return eng
}

// TestLookupBasic 验证等值关联、一对多与无匹配空数组。
func TestLookupBasic(t *testing.T) {
	eng := seedLookup(t)
	orders := eng.Collection("shop.orders")

	docs, err := orders.Aggregate([]bson.M{
		{"$lookup": bson.M{
			"from": "products", "localField": "sku", "foreignField": "code", "as": "prods",
		}},
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
	})
	if err != nil {
		t.Fatalf("$lookup 失败: %v", err)
	}
	if len(docs) != 3 {
		t.Fatalf("期望 3 条订单: %+v", docs)
	}
	// sku=A 匹配 2 个产品。
	if arr, _ := docs[0]["prods"].(bson.A); len(arr) != 2 {
		t.Errorf("sku=A 应匹配 2 个产品: %+v", docs[0]["prods"])
	}
	// sku=B 匹配 1 个。
	if arr, _ := docs[1]["prods"].(bson.A); len(arr) != 1 {
		t.Errorf("sku=B 应匹配 1 个产品: %+v", docs[1]["prods"])
	}
	// sku=Z 无匹配，空数组。
	if arr, _ := docs[2]["prods"].(bson.A); len(arr) != 0 {
		t.Errorf("sku=Z 应为空数组: %+v", docs[2]["prods"])
	}
}

// TestLookupThenUnwind 验证 $lookup 与 $unwind 衔接（拉平关联结果）。
func TestLookupThenUnwind(t *testing.T) {
	eng := seedLookup(t)
	orders := eng.Collection("shop.orders")

	docs, err := orders.Aggregate([]bson.M{
		{"$lookup": bson.M{"from": "products", "localField": "sku", "foreignField": "code", "as": "p"}},
		{"$unwind": "$p"},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	// A(2) + B(1) = 3 条；Z 无匹配被 $unwind 丢弃。
	if len(docs) != 3 {
		t.Errorf("期望展开后 3 条: %d", len(docs))
	}
}

// TestLookupBadSpec 验证缺字段的 $lookup 报错。
func TestLookupBadSpec(t *testing.T) {
	eng := seedLookup(t)
	orders := eng.Collection("shop.orders")
	cases := []bson.M{
		{"localField": "sku", "foreignField": "code", "as": "p"},          // 缺 from
		{"from": "products", "foreignField": "code", "as": "p"},           // 缺 localField
		{"from": "products", "localField": "sku", "as": "p"},              // 缺 foreignField
		{"from": "products", "localField": "sku", "foreignField": "code"}, // 缺 as
	}
	for i, spec := range cases {
		if _, err := orders.Aggregate([]bson.M{{"$lookup": spec}}); err == nil {
			t.Errorf("用例 %d 期望报错", i)
		}
	}
	// 参数非文档。
	if _, err := orders.Aggregate([]bson.M{{"$lookup": 1}}); err == nil {
		t.Error("$lookup 非文档应报错")
	}
}

// ---- 表达式 $project 测试 ----

// TestProjectExprArithmetic 验证算术表达式生成新字段。
func TestProjectExprArithmetic(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "price": 10, "qty": 3})

	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"total": bson.M{"$multiply": bson.A{"$price", "$qty"}},
			"_id":   0,
		}},
	})
	if err != nil {
		t.Fatalf("表达式投影失败: %v", err)
	}
	if docs[0]["total"].(float64) != 30 {
		t.Errorf("$multiply 结果应为 30: %+v", docs[0])
	}
}

// TestProjectExprString 验证字符串表达式 $concat/$toUpper。
func TestProjectExprString(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "first": "go", "last": "db"})
	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"full": bson.M{"$concat": bson.A{"$first", "-", "$last"}},
			"up":   bson.M{"$toUpper": "$first"},
		}},
	})
	if err != nil {
		t.Fatalf("字符串表达式失败: %v", err)
	}
	if docs[0]["full"] != "go-db" || docs[0]["up"] != "GO" {
		t.Errorf("字符串表达式结果错误: %+v", docs[0])
	}
}

// TestProjectExprCondAndCompare 验证 $cond 与比较表达式。
func TestProjectExprCondAndCompare(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "score": 80})
	c.InsertOne(bson.M{"_id": 2, "score": 50})

	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"pass": bson.M{"$cond": bson.A{
				bson.M{"$gte": bson.A{"$score", 60}}, "及格", "不及格",
			}},
		}},
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
	})
	if err != nil {
		t.Fatalf("$cond 失败: %v", err)
	}
	if docs[0]["pass"] != "及格" || docs[1]["pass"] != "不及格" {
		t.Errorf("$cond 结果错误: %+v", docs)
	}
}

// TestProjectExprIfNullAndSize 验证 $ifNull 与 $size。
func TestProjectExprIfNullAndSize(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "tags": bson.A{"a", "b"}})
	c.InsertOne(bson.M{"_id": 2})

	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"nick":  bson.M{"$ifNull": bson.A{"$nickname", "匿名"}},
			"ntags": bson.M{"$ifNull": bson.A{bson.M{"$size": bson.M{"$ifNull": bson.A{"$tags", bson.A{}}}}, 0}},
		}},
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
	})
	if err != nil {
		t.Fatalf("$ifNull/$size 失败: %v", err)
	}
	if docs[0]["ntags"].(int32) != 2 {
		t.Errorf("_id=1 ntags 应为 2: %+v", docs[0])
	}
	if docs[1]["nick"] != "匿名" {
		t.Errorf("_id=2 nick 应回退为 匿名: %+v", docs[1])
	}
}

// TestProjectExprLiteralAndNested 验证 $literal 与嵌套子文档构造。
func TestProjectExprLiteralAndNested(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "x": 5})
	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"flag": bson.M{"$literal": 1}, // 字面量 1，而非“包含标记”
			"info": bson.M{"doubled": bson.M{"$multiply": bson.A{"$x", 2}}},
		}},
	})
	if err != nil {
		t.Fatalf("$literal/嵌套失败: %v", err)
	}
	if docs[0]["flag"] != 1 {
		t.Errorf("$literal 应原样返回 1: %+v", docs[0])
	}
	info, ok := docs[0]["info"].(bson.M)
	if !ok || info["doubled"].(float64) != 10 {
		t.Errorf("嵌套表达式结果错误: %+v", docs[0])
	}
}

// TestProjectExprErrors 验证表达式错误处理：类型不匹配、除零、未知操作符。
func TestProjectExprErrors(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "name": "x", "n": 4})
	cases := []bson.M{
		{"$project": bson.M{"v": bson.M{"$multiply": bson.A{"$name", 2}}}}, // 字符串乘法
		{"$project": bson.M{"v": bson.M{"$divide": bson.A{"$n", 0}}}},      // 除零
		{"$project": bson.M{"v": bson.M{"$subtract": bson.A{1}}}},          // 操作数个数错
		{"$project": bson.M{"v": bson.M{"$nope": 1}}},                      // 未知操作符
		{"$project": bson.M{"v": bson.M{"$toUpper": bson.A{1, 2}}}},        // 参数个数错
		{"$project": bson.M{"v": bson.M{"$size": "$name"}}},                // $size 非数组
	}
	for i, p := range cases {
		if _, err := c.Aggregate([]bson.M{p}); err == nil {
			t.Errorf("表达式错误用例 %d 期望报错", i)
		}
	}
	// 空 $project。
	if _, err := c.Aggregate([]bson.M{{"$project": bson.M{}}}); err == nil {
		t.Error("空 $project 应报错")
	}
}

// TestUnwindThenGroup 验证 $unwind -> $group 阶段衔接（统计标签词频）。
func TestUnwindThenGroup(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "tags": bson.A{"go", "db"}})
	c.InsertOne(bson.M{"_id": 2, "tags": bson.A{"go", "kv"}})

	docs, err := c.Aggregate([]bson.M{
		{"$unwind": "$tags"},
		{"$group": bson.M{"_id": "$tags", "cnt": bson.M{"$sum": 1}}},
		{"$sort": bson.D{{Key: "_id", Value: 1}}},
	})
	if err != nil {
		t.Fatalf("聚合失败: %v", err)
	}
	// db:1, go:2, kv:1
	want := map[string]float64{"db": 1, "go": 2, "kv": 1}
	if len(docs) != 3 {
		t.Fatalf("期望 3 个标签分组: %+v", docs)
	}
	for _, d := range docs {
		if d["cnt"].(float64) != want[d["_id"].(string)] {
			t.Errorf("标签 %v 词频错误: %+v", d["_id"], d)
		}
	}
}

// TestProjectExprLogical 验证 $and/$or/$not 逻辑表达式。
func TestProjectExprLogical(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "a": 5, "active": true})

	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"both": bson.M{"$and": bson.A{bson.M{"$gt": bson.A{"$a", 1}}, "$active"}},
			"any":  bson.M{"$or": bson.A{false, bson.M{"$lt": bson.A{"$a", 1}}}},
			"neg":  bson.M{"$not": bson.A{"$active"}},
		}},
	})
	if err != nil {
		t.Fatalf("逻辑表达式失败: %v", err)
	}
	d := docs[0]
	if d["both"] != true {
		t.Errorf("$and 应为 true: %+v", d)
	}
	if d["any"] != false {
		t.Errorf("$or 应为 false: %+v", d)
	}
	if d["neg"] != false {
		t.Errorf("$not(true) 应为 false: %+v", d)
	}
}

// TestProjectExprComparisonAll 覆盖全部比较操作符与算术 $add/$mod。
func TestProjectExprComparisonAll(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "a": 5, "b": 3})

	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"eq":  bson.M{"$eq": bson.A{"$a", 5}},
			"ne":  bson.M{"$ne": bson.A{"$a", "$b"}},
			"gt":  bson.M{"$gt": bson.A{"$a", "$b"}},
			"gte": bson.M{"$gte": bson.A{"$a", 5}},
			"lt":  bson.M{"$lt": bson.A{"$b", "$a"}},
			"lte": bson.M{"$lte": bson.A{"$b", 3}},
			"sum": bson.M{"$add": bson.A{"$a", "$b"}},
			"mod": bson.M{"$mod": bson.A{"$a", "$b"}},
		}},
	})
	if err != nil {
		t.Fatalf("比较/算术表达式失败: %v", err)
	}
	d := docs[0]
	for _, k := range []string{"eq", "ne", "gt", "gte", "lt", "lte"} {
		if d[k] != true {
			t.Errorf("比较 %s 应为 true: %+v", k, d[k])
		}
	}
	if d["sum"].(float64) != 8 {
		t.Errorf("$add 应为 8: %+v", d["sum"])
	}
	if d["mod"].(float64) != 2 {
		t.Errorf("$mod 5%%3 应为 2: %+v", d["mod"])
	}
}

// TestProjectExprCondDocForm 验证 $cond 的文档形式 {if,then,else} 与 $toLower/$strLenCP。
func TestProjectExprCondDocForm(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "score": 90, "name": "Go"})

	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.M{
			"grade": bson.M{"$cond": bson.M{
				"if":   bson.M{"$gte": bson.A{"$score", 60}},
				"then": "pass",
				"else": "fail",
			}},
			"lower": bson.M{"$toLower": "$name"},
			"len":   bson.M{"$strLenCP": "$name"},
		}},
	})
	if err != nil {
		t.Fatalf("$cond 文档形式失败: %v", err)
	}
	d := docs[0]
	if d["grade"] != "pass" || d["lower"] != "go" || d["len"].(int32) != 2 {
		t.Errorf("$cond/$toLower/$strLenCP 结果错误: %+v", d)
	}
}

// TestProjectExprSubtract 验证 $subtract 与嵌套 bson.D 表达式求值。
func TestProjectExprSubtract(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "a": 10, "b": 4})
	docs, err := c.Aggregate([]bson.M{
		{"$project": bson.D{{Key: "diff", Value: bson.M{"$subtract": bson.A{"$a", "$b"}}}}},
	})
	if err != nil {
		t.Fatalf("$subtract 失败: %v", err)
	}
	if docs[0]["diff"].(float64) != 6 {
		t.Errorf("$subtract 应为 6: %+v", docs[0])
	}
}

// ---- 基准测试 ----

// benchEngineWithDocs 构造含 n 条文档的集合用于基准测试。
func benchEngineWithDocs(b *testing.B, n int) *Collection {
	b.Helper()
	store, err := storage.Open(storage.Options{Dir: b.TempDir()})
	if err != nil {
		b.Fatalf("打开存储失败: %v", err)
	}
	b.Cleanup(func() { store.Close() })
	c := New(store, nil).Collection("bench.items")
	for i := 0; i < n; i++ {
		c.InsertOne(bson.M{"_id": i, "cat": fmt.Sprintf("c%d", i%10), "tags": bson.A{"a", "b", "c"}, "price": i})
	}
	return c
}

// BenchmarkUnwind 测量大数据量下 $unwind 的执行效率。
func BenchmarkUnwind(b *testing.B) {
	c := benchEngineWithDocs(b, 1000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Aggregate([]bson.M{{"$unwind": "$tags"}}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkProjectExpr 测量表达式投影的执行效率。
func BenchmarkProjectExpr(b *testing.B) {
	c := benchEngineWithDocs(b, 1000)
	pipeline := []bson.M{{"$project": bson.M{
		"double": bson.M{"$multiply": bson.A{"$price", 2}},
		"label":  bson.M{"$toUpper": "$cat"},
	}}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Aggregate(pipeline); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkLookup 测量 $lookup 哈希关联在大数据量下的效率。
func BenchmarkLookup(b *testing.B) {
	store, err := storage.Open(storage.Options{Dir: b.TempDir()})
	if err != nil {
		b.Fatalf("打开存储失败: %v", err)
	}
	b.Cleanup(func() { store.Close() })
	eng := New(store, nil)
	left := eng.Collection("bench.left")
	right := eng.Collection("bench.right")
	for i := 0; i < 1000; i++ {
		left.InsertOne(bson.M{"_id": i, "k": i % 100})
		right.InsertOne(bson.M{"_id": i, "fk": i % 100})
	}
	pipeline := []bson.M{{"$lookup": bson.M{
		"from": "right", "localField": "k", "foreignField": "fk", "as": "joined",
	}}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := left.Aggregate(pipeline); err != nil {
			b.Fatal(err)
		}
	}
}
