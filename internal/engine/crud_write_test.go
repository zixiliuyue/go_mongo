// Package engine 的 FindAndModify 单元测试与基准测试。
//
// 覆盖内容：
//   - update 分支：new=false/true、按 sort 选中、fields 投影
//   - remove 分支：返回原文档、删除生效
//   - upsert 分支：未匹配插入、new 语义、upserted _id
//   - 未匹配且非 upsert：返回 nil
//   - 错误：remove 与 update 互斥、二者皆缺、remove 与 upsert 互斥
//   - 二级索引在 findAndModify 后保持一致
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/storage"
)

// TestFindAndModifyUpdateReturnOld 验证 new=false 返回更新前文档。
func TestFindAndModifyUpdateReturnOld(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "v": 10})

	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 1},
		Update: bson.M{"$set": bson.M{"v": 20}},
		New:    false,
	})
	if err != nil {
		t.Fatalf("findAndModify 失败: %v", err)
	}
	if !res.UpdatedExisting {
		t.Error("应标记 updatedExisting")
	}
	if res.Value["v"] != int32(10) {
		t.Errorf("new=false 应返回旧值 v=10: %+v", res.Value)
	}
	// 存储中应已更新为 20。
	doc, _ := c.FindOne(bson.M{"_id": 1})
	if doc["v"] != int32(20) {
		t.Errorf("存储中应更新为 v=20: %+v", doc)
	}
}

// TestFindAndModifyUpdateReturnNew 验证 new=true 返回更新后文档。
func TestFindAndModifyUpdateReturnNew(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "v": 10})

	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 1},
		Update: bson.M{"$inc": bson.M{"v": 5}},
		New:    true,
	})
	if err != nil {
		t.Fatalf("findAndModify 失败: %v", err)
	}
	if res.Value["v"] != 15.0 {
		t.Errorf("new=true 应返回新值 v=15: %+v", res.Value)
	}
}

// TestFindAndModifySortSelects 验证 sort 决定在多条匹配中选中哪一条。
func TestFindAndModifySortSelects(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "g": "x", "n": 3})
	c.InsertOne(bson.M{"_id": 2, "g": "x", "n": 1})
	c.InsertOne(bson.M{"_id": 3, "g": "x", "n": 2})

	// 按 n 升序，应选中 n=1 的文档（_id=2）。
	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"g": "x"},
		Sort:   []SortField{{Field: "n", Order: 1}},
		Update: bson.M{"$set": bson.M{"picked": true}},
		New:    true,
	})
	if err != nil {
		t.Fatalf("findAndModify 失败: %v", err)
	}
	if res.Value["_id"] != int32(2) {
		t.Errorf("sort 应选中 _id=2: %+v", res.Value)
	}
}

// TestFindAndModifyFieldsProjection 验证 fields 投影裁剪返回文档。
func TestFindAndModifyFieldsProjection(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "a": 1, "b": 2, "c": 3})

	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 1},
		Update: bson.M{"$set": bson.M{"a": 9}},
		New:    true,
		Fields: bson.M{"a": 1, "_id": 0},
	})
	if err != nil {
		t.Fatalf("findAndModify 失败: %v", err)
	}
	if _, ok := res.Value["b"]; ok {
		t.Errorf("投影应剔除 b: %+v", res.Value)
	}
	if res.Value["a"] != 9 {
		t.Errorf("应保留并更新 a: %+v", res.Value)
	}
}

// TestFindAndModifyRemove 验证 remove 分支返回原文档并删除。
func TestFindAndModifyRemove(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "v": 7})

	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 1},
		Remove: true,
	})
	if err != nil {
		t.Fatalf("findAndModify remove 失败: %v", err)
	}
	if res.Value["v"] != int32(7) {
		t.Errorf("remove 应返回被删文档: %+v", res.Value)
	}
	if n, _ := c.Count(bson.M{"_id": 1}); n != 0 {
		t.Errorf("文档应已被删除, 实际仍有 %d", n)
	}
}

// TestFindAndModifyUpsert 验证未匹配时 upsert 插入新文档。
func TestFindAndModifyUpsert(t *testing.T) {
	c := newTestCollection(t)

	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 100, "kind": "seed"},
		Update: bson.M{"$set": bson.M{"v": 1}},
		Upsert: true,
		New:    true,
	})
	if err != nil {
		t.Fatalf("upsert 失败: %v", err)
	}
	if res.Upserted != int(100) && res.Upserted != int32(100) && res.Upserted != 100 {
		t.Errorf("应返回 upserted _id=100: %+v", res.Upserted)
	}
	if res.Value == nil || res.Value["kind"] != "seed" || res.Value["v"] != int32(1) && res.Value["v"] != 1 {
		t.Errorf("upsert 新文档应含 query 等值字段与 update: %+v", res.Value)
	}
	// 存储中应存在。
	doc, _ := c.FindOne(bson.M{"_id": 100})
	if doc == nil {
		t.Error("upsert 文档应已写入存储")
	}
}

// TestFindAndModifyUpsertReturnOldNil 验证 upsert 且 new=false 时 value 为 nil。
func TestFindAndModifyUpsertReturnOldNil(t *testing.T) {
	c := newTestCollection(t)
	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 7},
		Update: bson.M{"$set": bson.M{"v": 1}},
		Upsert: true,
		New:    false,
	})
	if err != nil {
		t.Fatalf("upsert 失败: %v", err)
	}
	if res.Value != nil {
		t.Errorf("upsert 且 new=false 时 value 应为 nil: %+v", res.Value)
	}
	if res.Upserted == nil {
		t.Error("应返回 upserted _id")
	}
}

// TestFindAndModifyNotFoundNoUpsert 验证未匹配且非 upsert 返回 nil。
func TestFindAndModifyNotFoundNoUpsert(t *testing.T) {
	c := newTestCollection(t)
	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": "none"},
		Update: bson.M{"$set": bson.M{"v": 1}},
	})
	if err != nil {
		t.Fatalf("findAndModify 失败: %v", err)
	}
	if res.Value != nil || res.UpdatedExisting {
		t.Errorf("未匹配应返回空且未更新: %+v", res)
	}
}

// TestFindAndModifyErrors 验证参数互斥等错误。
func TestFindAndModifyErrors(t *testing.T) {
	c := newTestCollection(t)
	cases := []FindAndModifyOptions{
		{Query: bson.M{}, Remove: true, Update: bson.M{"$set": bson.M{"a": 1}}}, // remove+update 互斥
		{Query: bson.M{}}, // 二者皆缺
		{Query: bson.M{}, Remove: true, Upsert: true}, // remove+upsert 互斥
	}
	for i, opts := range cases {
		if _, err := c.FindAndModify(opts); err == nil {
			t.Errorf("用例 %d 期望报错", i)
		}
	}
}

// TestFindAndModifyIndexConsistency 验证 findAndModify 更新后二级索引保持一致。
func TestFindAndModifyIndexConsistency(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "k": "old"})

	if _, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 1},
		Update: bson.M{"$set": bson.M{"k": "new"}},
	}); err != nil {
		t.Fatalf("findAndModify 失败: %v", err)
	}
	if docs, _ := c.Find(bson.M{"k": "old"}, 0); len(docs) != 0 {
		t.Errorf("旧值不应再命中索引: %d", len(docs))
	}
	if docs, _ := c.Find(bson.M{"k": "new"}, 0); len(docs) != 1 {
		t.Errorf("新值应命中索引: %d", len(docs))
	}
}

// newFaultCollection 创建一个包装了故障注入存储的集合，返回集合与故障开关。
func newFaultCollection(t *testing.T, ns string) (*Collection, *faultStore) {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	fs := &faultStore{inner: store}
	return New(fs, nil).Collection(ns), fs
}

// TestFindAndModifyStoreErrors 覆盖 famUpdate/famRemove/famUpsert 的存储失败分支。
func TestFindAndModifyStoreErrors(t *testing.T) {
	// 更新失败：Put 故障。
	c, fs := newFaultCollection(t, "db.a")
	c.InsertOne(bson.M{"_id": 1, "v": 1})
	fs.failPut = true
	if _, err := c.FindAndModify(FindAndModifyOptions{
		Query: bson.M{"_id": 1}, Update: bson.M{"$set": bson.M{"v": 2}},
	}); err == nil {
		t.Error("Put 故障时更新应报错")
	}

	// 删除失败：Delete 故障。
	c2, fs2 := newFaultCollection(t, "db.b")
	c2.InsertOne(bson.M{"_id": 1})
	fs2.failDel = true
	if _, err := c2.FindAndModify(FindAndModifyOptions{
		Query: bson.M{"_id": 1}, Remove: true,
	}); err == nil {
		t.Error("Delete 故障时删除应报错")
	}

	// upsert 失败：Put 故障。
	c3, fs3 := newFaultCollection(t, "db.c")
	fs3.failPut = true
	if _, err := c3.FindAndModify(FindAndModifyOptions{
		Query: bson.M{"_id": 9}, Update: bson.M{"$set": bson.M{"v": 1}}, Upsert: true,
	}); err == nil {
		t.Error("Put 故障时 upsert 应报错")
	}
}

// TestFindAndModifyInvalidQuery 覆盖非法过滤条件的错误路径。
func TestFindAndModifyInvalidQuery(t *testing.T) {
	c := newTestCollection(t)
	if _, err := c.FindAndModify(FindAndModifyOptions{
		Query: bson.M{"a": bson.M{"$bad": 1}}, Update: bson.M{"$set": bson.M{"v": 1}},
	}); err == nil {
		t.Error("非法过滤条件应报错")
	}
}

// TestFindAndModifyBadUpdate 覆盖 applyUpdate 失败路径（不支持的操作符）。
func TestFindAndModifyBadUpdate(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1})
	if _, err := c.FindAndModify(FindAndModifyOptions{
		Query: bson.M{"_id": 1}, Update: bson.M{"$bogus": bson.M{"v": 2}},
	}); err == nil {
		t.Error("不支持的更新操作符应报错")
	}
}

// TestBuildUpsertDoc 直接验证 upsert 文档构造：等值字段带入、操作符条件与顶层 $ 键忽略。
func TestBuildUpsertDoc(t *testing.T) {
	// query 含等值字段 a、操作符条件 b（{$gt:1}）、顶层 $or，update 用 $set 增字段。
	query := bson.M{
		"a":   "x",
		"b":   bson.M{"$gt": 1},
		"$or": bson.A{bson.M{"c": 1}},
	}
	doc, err := buildUpsertDoc(query, bson.M{"$set": bson.M{"d": 2}})
	if err != nil {
		t.Fatalf("构造 upsert 文档失败: %v", err)
	}
	if doc["a"] != "x" {
		t.Errorf("等值字段 a 应带入: %+v", doc)
	}
	if _, ok := doc["b"]; ok {
		t.Errorf("操作符条件 b 不应带入: %+v", doc)
	}
	if _, ok := doc["$or"]; ok {
		t.Errorf("顶层 $or 不应带入: %+v", doc)
	}
	if doc["d"] != 2 {
		t.Errorf("update $set 应生效: %+v", doc)
	}
}

// TestBuildUpsertDocReplacement 验证整体替换文档的 upsert 构造。
func TestBuildUpsertDocReplacement(t *testing.T) {
	doc, err := buildUpsertDoc(bson.M{"a": 1}, bson.M{"only": "field"})
	if err != nil {
		t.Fatalf("构造 upsert 文档失败: %v", err)
	}
	// 整体替换：a（query 带入）被替换文档清空，仅保留替换字段。
	if doc["only"] != "field" {
		t.Errorf("替换字段应生效: %+v", doc)
	}
}

// TestFindAndModifySortTieBreak 验证多级排序键的次级比较（tie-break）。
func TestFindAndModifySortTieBreak(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "p": 1, "s": 2})
	c.InsertOne(bson.M{"_id": 2, "p": 1, "s": 1}) // p 相同，s 更小 => 选中
	c.InsertOne(bson.M{"_id": 3, "p": 2, "s": 0})

	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{},
		Sort:   []SortField{{Field: "p", Order: 1}, {Field: "s", Order: 1}},
		Update: bson.M{"$set": bson.M{"hit": 1}},
		New:    true,
	})
	if err != nil {
		t.Fatalf("findAndModify 失败: %v", err)
	}
	if res.Value["_id"] != int32(2) {
		t.Errorf("多级排序应选中 _id=2: %+v", res.Value)
	}
}

// TestFindAndModifyRemoveWithFields 验证 remove 分支的 fields 投影。
func TestFindAndModifyRemoveWithFields(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "a": 1, "b": 2})
	res, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 1},
		Remove: true,
		Fields: bson.M{"a": 1, "_id": 0},
	})
	if err != nil {
		t.Fatalf("remove 失败: %v", err)
	}
	if _, ok := res.Value["b"]; ok {
		t.Errorf("remove 投影应剔除 b: %+v", res.Value)
	}
}

// BenchmarkFindAndModify 测量 findAndModify 在 1000 文档集合上的执行效率。
func BenchmarkFindAndModify(b *testing.B) {
	c := benchEngineWithDocs(b, 1000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.FindAndModify(FindAndModifyOptions{
			Query:  bson.M{"_id": i % 1000},
			Update: bson.M{"$inc": bson.M{"price": 1}},
			New:    true,
		}); err != nil {
			b.Fatal(err)
		}
	}
}
