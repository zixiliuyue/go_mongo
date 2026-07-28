// Package engine 的查询排序 Sort 功能单元测试。
//
// 本文件覆盖 FindWithSort 方法的测试用例，包括：
//   - 正常业务流程：单字段/多字段排序，升序/降序组合
//   - 边界条件处理：空集合、空排序字段、缺失字段排序
//   - 异常情况错误处理：非法排序方向
//
// 所有测试用例均包含详尽的中文注释，说明测试目的、验证要点和预期结果。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// ---- 单字段排序测试 ----

// TestSortAscending 验证单字段升序排序的正确性。
//
// 测试逻辑：
//   - 插入 3 个文档，age 字段值分别为 30, 25, 35
//   - 使用 FindWithSort 按 age 升序排序
//   - 验证结果按 age 从小到大排列
//
// 预期结果：文档顺序为 age=25, 30, 35。
func TestSortAscending(t *testing.T) {
	c := newTestCollection(t)
	// 插入无序数据：age 分别为 30, 25, 35。
	c.InsertOne(bson.M{"_id": "s1", "name": "a", "age": 30})
	c.InsertOne(bson.M{"_id": "s2", "name": "b", "age": 25})
	c.InsertOne(bson.M{"_id": "s3", "name": "c", "age": 35})

	// 按 age 升序（1）排序。
	docs, err := c.FindWithSort(bson.M{}, []SortField{{Field: "age", Order: 1}}, 0)
	if err != nil {
		t.Fatalf("升序排序失败: %v", err)
	}
	if len(docs) != 3 {
		t.Fatalf("期望 3 个文档, 实际 %d", len(docs))
	}
	// 验证升序结果：age 递增。
	if docs[0]["age"] != int32(25) || docs[1]["age"] != int32(30) || docs[2]["age"] != int32(35) {
		t.Errorf("升序排序结果错误: %+v", docs)
	}
}

// TestSortDescending 验证单字段降序排序的正确性。
//
// 测试逻辑：
//   - 插入文档，age 分别为 30, 25, 35
//   - 按 age 降序（-1）排序
//   - 验证结果按 age 从大到小排列
//
// 预期结果：文档顺序为 age=35, 30, 25。
func TestSortDescending(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "s1", "name": "a", "age": 30})
	c.InsertOne(bson.M{"_id": "s2", "name": "b", "age": 25})
	c.InsertOne(bson.M{"_id": "s3", "name": "c", "age": 35})

	// 按 age 降序（-1）排序。
	docs, err := c.FindWithSort(bson.M{}, []SortField{{Field: "age", Order: -1}}, 0)
	if err != nil {
		t.Fatalf("降序排序失败: %v", err)
	}
	// 验证降序结果：age 递减。
	if docs[0]["age"] != int32(35) || docs[1]["age"] != int32(30) || docs[2]["age"] != int32(25) {
		t.Errorf("降序排序结果错误: %+v", docs)
	}
}

// TestSortString 验证字符串字段的排序正确性。
//
// 测试逻辑：
//   - 插入 3 个文档，name 字段值分别为 "charlie", "alice", "bob"
//   - 按 name 升序排序
//   - 验证结果按字典序排列
//
// 预期结果：文档顺序为 alice, bob, charlie。
func TestSortString(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "s1", "name": "charlie"})
	c.InsertOne(bson.M{"_id": "s2", "name": "alice"})
	c.InsertOne(bson.M{"_id": "s3", "name": "bob"})

	docs, err := c.FindWithSort(bson.M{}, []SortField{{Field: "name", Order: 1}}, 0)
	if err != nil {
		t.Fatalf("字符串排序失败: %v", err)
	}
	if docs[0]["name"] != "alice" || docs[1]["name"] != "bob" || docs[2]["name"] != "charlie" {
		t.Errorf("字符串排序结果错误: %+v", docs)
	}
}

// ---- 多级排序测试 ----

// TestSortMultiField 验证多字段排序的正确性。
//
// 测试逻辑：
//   - 插入 4 个文档，按 score 降序、name 升序（多级排序键）
//   - 先比较 score 降序，score 相同时按 name 升序
//   - 验证二级排序键在首级相同的情况下正确生效
//
// 预期结果：score 降序排列，score 相同的按 name 字典序升序。
func TestSortMultiField(t *testing.T) {
	c := newTestCollection(t)
	// 构造数据：score=100 的有 bob 和 alice，score=50 的有 dave。
	c.InsertOne(bson.M{"_id": "s1", "name": "bob", "score": 100})
	c.InsertOne(bson.M{"_id": "s2", "name": "alice", "score": 100})
	c.InsertOne(bson.M{"_id": "s3", "name": "dave", "score": 50})

	// 多级排序：score 降序（-1），name 升序（1）。
	docs, err := c.FindWithSort(bson.M{}, []SortField{
		{Field: "score", Order: -1},
		{Field: "name", Order: 1},
	}, 0)
	if err != nil {
		t.Fatalf("多级排序失败: %v", err)
	}
	if len(docs) != 3 {
		t.Fatalf("期望 3 个文档, 实际 %d", len(docs))
	}
	// 验证：score=100 的在前，其中 alice 在 bob 前（name 升序），score=50 的在最后。
	if docs[0]["name"] != "alice" || docs[1]["name"] != "bob" || docs[2]["name"] != "dave" {
		t.Errorf("多级排序结果错误: %+v", docs)
	}
}

// ---- 排序与过滤组合测试 ----

// TestSortWithFilter 验证排序与过滤条件组合使用。
//
// 测试逻辑：
//   - 插入 4 个文档，其中 2 个满足过滤条件（status="active"）
//   - 先过滤，再排序，验证结果只包含过滤后的文档且已排序
//
// 预期结果：仅返回 status="active" 的文档，且按 age 升序排列。
func TestSortWithFilter(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "s1", "status": "active", "age": 30})
	c.InsertOne(bson.M{"_id": "s2", "status": "inactive", "age": 20})
	c.InsertOne(bson.M{"_id": "s3", "status": "active", "age": 25})
	c.InsertOne(bson.M{"_id": "s4", "status": "inactive", "age": 35})

	docs, err := c.FindWithSort(
		bson.M{"status": "active"},            // 过滤条件：仅 active 状态
		[]SortField{{Field: "age", Order: 1}}, // 按 age 升序
		0,
	)
	if err != nil {
		t.Fatalf("排序+过滤失败: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("期望 2 个文档, 实际 %d", len(docs))
	}
	// 验证：仅 2 个 active 文档，且年龄升序。
	if docs[0]["_id"] != "s3" || docs[1]["_id"] != "s1" {
		t.Errorf("排序+过滤结果错误: ids=%v %v", docs[0]["_id"], docs[1]["_id"])
	}
}

// ---- 排序与 Limit 组合测试 ----

// TestSortWithLimit 验证排序后取 Top-N 的正确性。
//
// 测试逻辑：
//   - 插入 5 个不同分数的文档
//   - 按 score 降序排序，取前 3 条
//   - 验证返回的是分数最高的 3 个文档
//
// 预期结果：返回 score 最高的 3 个文档，按降序排列。
func TestSortWithLimit(t *testing.T) {
	c := newTestCollection(t)
	for i := 1; i <= 5; i++ {
		c.InsertOne(bson.M{"_id": i, "score": i * 10})
	}
	// 降序排序，取前 3 条。
	docs, err := c.FindWithSort(
		bson.M{},
		[]SortField{{Field: "score", Order: -1}},
		3,
	)
	if err != nil {
		t.Fatalf("排序+limit 失败: %v", err)
	}
	if len(docs) != 3 {
		t.Fatalf("期望 limit=3 返回 3 条, 实际 %d", len(docs))
	}
	// 验证：分数最高的 3 条分别为 50, 40, 30。
	if docs[0]["score"] != int32(50) || docs[1]["score"] != int32(40) || docs[2]["score"] != int32(30) {
		t.Errorf("排序+limit 结果错误: %+v", docs)
	}
}

// ---- 边界条件测试 ----

// TestSortEmptyCollection 验证空集合排序不报错。
//
// 测试逻辑：
//   - 对没有数据的集合执行排序
//   - 验证返回空切片而非 error
//
// 预期结果：返回空切片，无错误。
func TestSortEmptyCollection(t *testing.T) {
	c := newTestCollection(t)
	docs, err := c.FindWithSort(bson.M{}, []SortField{{Field: "age", Order: 1}}, 0)
	if err != nil {
		t.Fatalf("空集合排序不应报错: %v", err)
	}
	if len(docs) != 0 {
		t.Errorf("空集合期望返回 0 条, 实际 %d", len(docs))
	}
}

// TestSortEmptySortFields 验证空排序字段列表时保持原顺序。
//
// 测试逻辑：
//   - 插入 3 个文档
//   - 使用空的排序字段列表查询
//   - 验证返回所有文档（顺序为扫描顺序，即存储中的顺序）
//
// 预期结果：返回所有文档，无错误。
func TestSortEmptySortFields(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "s1"})
	c.InsertOne(bson.M{"_id": "s2"})

	docs, err := c.FindWithSort(bson.M{}, []SortField{}, 0)
	if err != nil {
		t.Fatalf("空排序字段不应报错: %v", err)
	}
	if len(docs) != 2 {
		t.Errorf("期望返回 2 条, 实际 %d", len(docs))
	}
}

// TestSortStableOrder 验证排序的稳定性：相等元素的相对顺序保持不变。
//
// 测试逻辑：
//   - 插入 3 个文档，score 全部相同，只有 _id 不同
//   - 按 score 排序后，验证相等元素的相对顺序不变
//   - 使用 sort.SliceStable 保证稳定性
//
// 预期结果：相等元素维持插入时的相对顺序。
func TestSortStableOrder(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "first", "score": 100})
	c.InsertOne(bson.M{"_id": "second", "score": 100})
	c.InsertOne(bson.M{"_id": "third", "score": 100})

	docs, _ := c.FindWithSort(bson.M{}, []SortField{{Field: "score", Order: 1}}, 0)
	if docs[0]["_id"] != "first" || docs[1]["_id"] != "second" || docs[2]["_id"] != "third" {
		t.Errorf("稳定排序失败：期望保持插入顺序, 实际 ids=%v %v %v",
			docs[0]["_id"], docs[1]["_id"], docs[2]["_id"])
	}
}

// TestSortMissingField 验证缺失排序字段的文档排序行为。
//
// 测试逻辑：
//   - 插入 3 个文档，其中 1 个缺少排序字段 age
//   - 按 age 升序排序
//   - 缺失字段视为 nil，在 BSON 排序中 nil 序号最小（排在最前）
//
// 预期结果：缺失 age 的文档排在最前面。
func TestSortMissingField(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "s1", "name": "a", "age": 30})
	c.InsertOne(bson.M{"_id": "s2", "name": "b"}) // 无 age 字段
	c.InsertOne(bson.M{"_id": "s3", "name": "c", "age": 25})

	docs, _ := c.FindWithSort(bson.M{}, []SortField{{Field: "age", Order: 1}}, 0)
	// 缺失 age 的文档排在最前（nil 序号最小），然后是 age=25，最后 age=30。
	if docs[0]["_id"] != "s2" || docs[1]["_id"] != "s3" || docs[2]["_id"] != "s1" {
		t.Errorf("缺失字段排序结果错误: ids=%v %v %v",
			docs[0]["_id"], docs[1]["_id"], docs[2]["_id"])
	}
}

// ---- 异常情况测试 ----

// TestSortInvalidOrder 验证非法排序方向时报错。
//
// 测试逻辑：
//   - 使用非法排序方向（如 0、2、-2 等非 1 或 -1 的值）
//   - 验证 FindWithSort 返回错误
//
// 预期结果：返回 CodeBadValue 错误。
func TestSortInvalidOrder(t *testing.T) {
	c := newTestCollection(t)
	// 排序方向 0 非法。
	_, err := c.FindWithSort(bson.M{}, []SortField{{Field: "age", Order: 0}}, 0)
	if err == nil {
		t.Fatal("期望非法排序方向 0 报错")
	}
	// 排序方向 2 非法。
	_, err = c.FindWithSort(bson.M{}, []SortField{{Field: "age", Order: 2}}, 0)
	if err == nil {
		t.Fatal("期望非法排序方向 2 报错")
	}
}

// TestSortInvalidFilter 验证非法过滤条件在排序查询中正确报错。
//
// 测试逻辑：
//   - 使用不存在的操作符作为过滤条件
//   - 验证 FindWithSort 透传过滤编译错误
//
// 预期结果：返回错误，不执行排序。
func TestSortInvalidFilter(t *testing.T) {
	c := newTestCollection(t)
	_, err := c.FindWithSort(
		bson.M{"a": bson.M{"$unknown": 1}},
		[]SortField{{Field: "age", Order: 1}},
		0,
	)
	if err == nil {
		t.Fatal("期望非法过滤条件报错")
	}
}

// ---- 集成测试 ----

// TestSortWithEnginePersistence 验证排序结果在引擎层持久化后依然正确。
//
// 测试逻辑：
//   - 通过引擎插入一组文档
//   - 执行排序查询
//   - 验证排序结果正确
//   - 再次插入文档并重新排序，验证新数据生效
//
// 预期结果：排序结果随数据变化而正确更新。
func TestSortWithEnginePersistence(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "s1", "val": 3})
	c.InsertOne(bson.M{"_id": "s2", "val": 1})
	c.InsertOne(bson.M{"_id": "s3", "val": 2})

	docs, _ := c.FindWithSort(bson.M{}, []SortField{{Field: "val", Order: 1}}, 0)
	// 升序排序后 val 应为 1, 2, 3。
	if docs[0]["_id"] != "s2" || docs[1]["_id"] != "s3" || docs[2]["_id"] != "s1" {
		t.Errorf("第一轮排序结果错误: %+v", docs)
	}
	// 插入新文档后重新排序。
	c.InsertOne(bson.M{"_id": "s4", "val": 0})
	docs, _ = c.FindWithSort(bson.M{}, []SortField{{Field: "val", Order: 1}}, 0)
	if docs[0]["_id"] != "s4" {
		t.Errorf("新文档插入后排序结果错误: %+v", docs)
	}
}
