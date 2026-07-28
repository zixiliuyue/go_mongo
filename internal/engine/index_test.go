// Package engine 的二级索引（secondary index）单元测试。
//
// 覆盖内容：
//   - 创建索引并回填现有文档，等值查询命中索引返回正确结果
//   - 插入 / 更新 / 删除后索引与数据保持一致
//   - 复合索引的全等值命中
//   - 索引不命中（范围查询、字段缺失）时回退全扫描仍正确
//   - 创建 / 列出 / 删除索引的管理语义
//   - 非法参数错误处理
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestIndexEqualityHit 验证等值查询命中索引后仍返回正确文档。
func TestIndexEqualityHit(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": 1, "city": "北京", "age": 30})
	c.InsertOne(bson.M{"_id": 2, "city": "上海", "age": 25})
	c.InsertOne(bson.M{"_id": 3, "city": "北京", "age": 40})

	if err := c.CreateIndex("city_1", []IndexKey{{Field: "city", Order: 1}}); err != nil {
		t.Fatalf("创建索引失败: %v", err)
	}

	docs, err := c.Find(bson.M{"city": "北京"}, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(docs) != 2 {
		t.Errorf("期望命中 2 个北京文档, 实际 %d", len(docs))
	}
}

// TestIndexBackfill 验证创建索引前已有的文档会被正确回填。
func TestIndexBackfill(t *testing.T) {
	c := newTestCollection(t)
	// 先插入数据，再建索引。
	c.InsertOne(bson.M{"_id": 1, "k": "x"})
	c.InsertOne(bson.M{"_id": 2, "k": "x"})
	if err := c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}}); err != nil {
		t.Fatalf("创建索引失败: %v", err)
	}
	docs, _ := c.Find(bson.M{"k": "x"}, 0)
	if len(docs) != 2 {
		t.Errorf("回填后应命中 2 条, 实际 %d", len(docs))
	}
}

// TestIndexMaintainOnInsert 验证建索引后新插入文档进入索引。
func TestIndexMaintainOnInsert(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "k": "y"})
	docs, _ := c.Find(bson.M{"k": "y"}, 0)
	if len(docs) != 1 {
		t.Errorf("插入后索引应命中 1 条, 实际 %d", len(docs))
	}
}

// TestIndexMaintainOnUpdate 验证更新字段值后索引随之更新。
func TestIndexMaintainOnUpdate(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "k": "old"})

	if _, err := c.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"k": "new"}}); err != nil {
		t.Fatalf("更新失败: %v", err)
	}

	// 旧值不应再命中。
	if docs, _ := c.Find(bson.M{"k": "old"}, 0); len(docs) != 0 {
		t.Errorf("更新后旧值不应命中, 实际 %d", len(docs))
	}
	// 新值应命中。
	if docs, _ := c.Find(bson.M{"k": "new"}, 0); len(docs) != 1 {
		t.Errorf("更新后新值应命中 1 条, 实际 %d", len(docs))
	}
}

// TestIndexMaintainOnDelete 验证删除文档后索引移除对应条目。
func TestIndexMaintainOnDelete(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "k": "z"})
	c.InsertOne(bson.M{"_id": 2, "k": "z"})

	if _, err := c.DeleteOne(bson.M{"_id": 1}); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	docs, _ := c.Find(bson.M{"k": "z"}, 0)
	if len(docs) != 1 {
		t.Errorf("删除一条后应剩 1 条, 实际 %d", len(docs))
	}
}

// TestCompoundIndexHit 验证复合索引在全等值约束下命中。
func TestCompoundIndexHit(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("city_age", []IndexKey{{Field: "city", Order: 1}, {Field: "age", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "city": "北京", "age": 30})
	c.InsertOne(bson.M{"_id": 2, "city": "北京", "age": 40})

	docs, _ := c.Find(bson.M{"city": "北京", "age": 30}, 0)
	if len(docs) != 1 || docs[0]["_id"] != int32(1) {
		t.Errorf("复合索引应精确命中 _id=1: %+v", docs)
	}
}

// TestIndexFallbackRange 验证范围查询不命中等值索引，仍能通过全扫描返回正确结果。
func TestIndexFallbackRange(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("age_1", []IndexKey{{Field: "age", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "age": 20})
	c.InsertOne(bson.M{"_id": 2, "age": 30})

	docs, _ := c.Find(bson.M{"age": bson.M{"$gte": 25}}, 0)
	if len(docs) != 1 || docs[0]["_id"] != int32(2) {
		t.Errorf("范围查询应回退全扫描并命中 _id=2: %+v", docs)
	}
}

// TestIndexEqViaEqOperator 验证 {$eq: v} 写法也能命中等值索引。
func TestIndexEqViaEqOperator(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "k": "v"})

	docs, _ := c.Find(bson.M{"k": bson.M{"$eq": "v"}}, 0)
	if len(docs) != 1 {
		t.Errorf("$eq 应命中索引返回 1 条, 实际 %d", len(docs))
	}
}

// TestIndexMultiConditionRecheck 验证命中索引后仍复核其他过滤条件。
func TestIndexMultiConditionRecheck(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("city_1", []IndexKey{{Field: "city", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "city": "北京", "age": 30})
	c.InsertOne(bson.M{"_id": 2, "city": "北京", "age": 40})

	// city 命中索引，age 需复核。
	docs, _ := c.Find(bson.M{"city": "北京", "age": bson.M{"$gt": 35}}, 0)
	if len(docs) != 1 || docs[0]["_id"] != int32(2) {
		t.Errorf("命中索引后应复核 age>35 得 _id=2: %+v", docs)
	}
}

// TestListAndDropIndex 验证索引的列出与删除。
func TestListAndDropIndex(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.CreateIndex("m_1", []IndexKey{{Field: "m", Order: -1}})

	if len(c.ListIndexes()) != 2 {
		t.Fatalf("期望 2 个索引")
	}
	if !c.DropIndex("k_1") {
		t.Error("删除已存在索引应返回 true")
	}
	if c.DropIndex("not_exist") {
		t.Error("删除不存在索引应返回 false")
	}
	if len(c.ListIndexes()) != 1 {
		t.Errorf("删除后应剩 1 个索引")
	}
}

// TestCreateIndexIdempotent 验证同名索引重复创建为幂等。
func TestCreateIndexIdempotent(t *testing.T) {
	c := newTestCollection(t)
	if err := c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}}); err != nil {
		t.Fatalf("重复创建同名索引应幂等成功: %v", err)
	}
	if len(c.ListIndexes()) != 1 {
		t.Errorf("同名索引不应重复添加")
	}
}

// TestCreateIndexBadArgs 验证非法索引参数报错。
func TestCreateIndexBadArgs(t *testing.T) {
	c := newTestCollection(t)
	if err := c.CreateIndex("", []IndexKey{{Field: "k", Order: 1}}); err == nil {
		t.Error("空索引名应报错")
	}
	if err := c.CreateIndex("x", nil); err == nil {
		t.Error("空字段应报错")
	}
}

// TestIndexSparseMissingField 验证索引字段缺失的文档不进入索引（稀疏语义）。
func TestIndexSparseMissingField(t *testing.T) {
	c := newTestCollection(t)
	c.CreateIndex("k_1", []IndexKey{{Field: "k", Order: 1}})
	c.InsertOne(bson.M{"_id": 1, "k": "a"})
	c.InsertOne(bson.M{"_id": 2}) // 无 k 字段

	// 查询 k=a 命中索引，仅返回有该字段的文档。
	docs, _ := c.Find(bson.M{"k": "a"}, 0)
	if len(docs) != 1 || docs[0]["_id"] != int32(1) {
		t.Errorf("稀疏索引应仅命中含字段的文档: %+v", docs)
	}
}
