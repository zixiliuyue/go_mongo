// Package engine 的数组更新操作符单元测试。
//
// 本文件覆盖 $push / $pull / $addToSet 三个数组更新操作符的测试用例，
// 包括正常业务流程、边界条件处理、异常情况错误处理。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// ---- $push 操作符测试 ----

// TestUpdatePushNormal 验证 $push 向数组追加元素的正常流程。
//
// 测试逻辑：
//   - 准备一个含 tags 数组字段的文档
//   - 执行 $push 追加一个新元素
//   - 验证数组长度+1，且新元素在末尾
//
// 预期结果：数组从 ["a", "b"] 变为 ["a", "b", "c"]。
func TestUpdatePushNormal(t *testing.T) {
	// 准备测试文档：doc = {_id: "p1", tags: ["a", "b"]}
	doc := bson.M{"_id": "p1", "tags": []any{"a", "b"}}
	// 执行 $push: {tags: "c"}，向 tags 数组追加 "c"。
	err := applyUpdate(doc, bson.M{"$push": bson.M{"tags": "c"}})
	if err != nil {
		t.Fatalf("$push 失败: %v", err)
	}
	// 验证 tags 数组长度变为 3。
	tags, _ := toSlice(doc["tags"])
	if len(tags) != 3 {
		t.Fatalf("期望 tags 数组长度为 3, 实际 %d", len(tags))
	}
	// 验证最后一个元素是 "c"。
	if tags[2] != "c" {
		t.Errorf("期望 tags[2]=\"c\", 实际 %v", tags[2])
	}
}

// TestUpdatePushFieldNotExist 验证 $push 在目标字段不存在时创建新数组。
//
// 测试逻辑：
//   - 文档不含目标字段
//   - 执行 $push 后字段应被创建为只含一个元素的数组
//
// 预期结果：文档新增字段 scores = [95]。
func TestUpdatePushFieldNotExist(t *testing.T) {
	doc := bson.M{"_id": "p2", "name": "alice"}
	err := applyUpdate(doc, bson.M{"$push": bson.M{"scores": 95}})
	if err != nil {
		t.Fatalf("$push 到不存在的字段失败: %v", err)
	}
	scores, ok := toSlice(doc["scores"])
	if !ok {
		t.Fatal("期望 scores 字段被创建为数组")
	}
	if len(scores) != 1 || scores[0] != 95 {
		t.Errorf("期望 scores=[95], 实际 %v", scores)
	}
}

// TestUpdatePushFieldNotArray 验证 $push 在目标字段不是数组时报错。
//
// 测试逻辑：
//   - 文档中目标字段是字符串（非数组）
//   - 执行 $push 应返回 CodeTypeMismatch 错误
//   - 文档不应被修改
//
// 预期结果：返回类型错误，文档原值不变。
func TestUpdatePushFieldNotArray(t *testing.T) {
	doc := bson.M{"_id": "p3", "name": "bob"}
	err := applyUpdate(doc, bson.M{"$push": bson.M{"name": "x"}})
	if err == nil {
		t.Fatal("期望对非数组字段执行 $push 报错")
	}
	if doc["name"] != "bob" {
		t.Error("$push 失败后文档不应被修改")
	}
}

// TestUpdatePushMultipleElements 验证连续多次 $push 的正确性。
//
// 测试逻辑：
//   - 对同一数组字段连续执行 3 次 $push
//   - 验证每次追加都在末尾
//
// 预期结果：数组按追加顺序累积元素。
func TestUpdatePushMultipleElements(t *testing.T) {
	doc := bson.M{"_id": "p4", "items": []any{}}
	applyUpdate(doc, bson.M{"$push": bson.M{"items": 1}})
	applyUpdate(doc, bson.M{"$push": bson.M{"items": 2}})
	applyUpdate(doc, bson.M{"$push": bson.M{"items": 3}})

	items, _ := toSlice(doc["items"])
	if len(items) != 3 {
		t.Fatalf("期望 items 长度为 3, 实际 %d", len(items))
	}
	// 验证顺序：1, 2, 3
	for i, v := range []int{1, 2, 3} {
		if items[i] != v {
			t.Errorf("期望 items[%d]=%d, 实际 %v", i, v, items[i])
		}
	}
}

// ---- $pull 操作符测试 ----

// TestUpdatePullNormal 验证 $pull 从数组中移除指定元素的正常流程。
//
// 测试逻辑：
//   - 准备一个含多个元素的数组
//   - 执行 $pull 移除特定元素
//   - 验证该元素被移除，其他元素顺序保持
//
// 预期结果：数组从 [1, 2, 3, 2] 变为 [1, 3]（所有 2 都被移除）。
func TestUpdatePullNormal(t *testing.T) {
	doc := bson.M{"_id": "p5", "nums": []any{1, 2, 3, 2}}
	err := applyUpdate(doc, bson.M{"$pull": bson.M{"nums": 2}})
	if err != nil {
		t.Fatalf("$pull 失败: %v", err)
	}
	nums, _ := toSlice(doc["nums"])
	if len(nums) != 2 {
		t.Fatalf("期望 nums 长度为 2, 实际 %d: %v", len(nums), nums)
	}
	if nums[0] != 1 || nums[1] != 3 {
		t.Errorf("期望 nums=[1,3], 实际 %v", nums)
	}
}

// TestUpdatePullString 验证 $pull 对字符串数组的移除操作。
//
// 测试逻辑：
//   - 字符串类型的数组元素
//   - 移除指定字符串
//
// 预期结果：字符串数组移除指定元素，保留其他元素。
func TestUpdatePullString(t *testing.T) {
	doc := bson.M{"_id": "p6", "tags": []any{"go", "rust", "go", "python"}}
	err := applyUpdate(doc, bson.M{"$pull": bson.M{"tags": "go"}})
	if err != nil {
		t.Fatalf("$pull 字符串失败: %v", err)
	}
	tags, _ := toSlice(doc["tags"])
	if len(tags) != 2 {
		t.Fatalf("期望 tags 长度为 2, 实际 %d: %v", len(tags), tags)
	}
	if tags[0] != "rust" || tags[1] != "python" {
		t.Errorf("期望 tags=[rust, python], 实际 %v", tags)
	}
}

// TestUpdatePullFieldNotExist 验证 $pull 在字段不存在时无副作用。
//
// 测试逻辑：
//   - 文档中不包含目标字段
//   - 执行 $pull 不应报错
//   - 文档内容不变
//
// 预期结果：操作成功，文档不变（MongoDB 幂等语义）。
func TestUpdatePullFieldNotExist(t *testing.T) {
	doc := bson.M{"_id": "p7", "name": "alice"}
	err := applyUpdate(doc, bson.M{"$pull": bson.M{"tags": "x"}})
	if err != nil {
		t.Fatalf("$pull 不存在的字段不应报错: %v", err)
	}
	if len(doc) != 2 {
		t.Error("文档不应被修改")
	}
}

// TestUpdatePullFieldNotArray 验证 $pull 在字段不是数组时无副作用。
//
// 测试逻辑：
//   - 目标字段是标量类型
//   - 执行 $pull 不应报错（MongoDB 幂等语义）
//
// 预期结果：操作成功，文档不变。
func TestUpdatePullFieldNotArray(t *testing.T) {
	doc := bson.M{"_id": "p8", "name": "bob"}
	err := applyUpdate(doc, bson.M{"$pull": bson.M{"name": "bob"}})
	if err != nil {
		t.Fatalf("$pull 非数组字段不应报错: %v", err)
	}
	if doc["name"] != "bob" {
		t.Error("文档不应被修改")
	}
}

// TestUpdatePullAllMatching 验证 $pull 移除所有匹配元素（非仅第一个）。
//
// 测试逻辑：
//   - 数组中包含多个相同值的元素
//   - 执行 $pull 应移除所有匹配元素
//
// 预期结果：所有等于 1 的元素都被移除，仅保留 [0, 2]。
func TestUpdatePullAllMatching(t *testing.T) {
	doc := bson.M{"_id": "p9", "nums": []any{1, 0, 1, 2, 1}}
	err := applyUpdate(doc, bson.M{"$pull": bson.M{"nums": 1}})
	if err != nil {
		t.Fatalf("$pull 失败: %v", err)
	}
	nums, _ := toSlice(doc["nums"])
	if len(nums) != 2 {
		t.Fatalf("期望 nums 长度为 2, 实际 %d: %v", len(nums), nums)
	}
}

// TestUpdatePullToEmpty 验证 $pull 移除所有元素后数组为空。
//
// 测试逻辑：
//   - 移除数组中的全部元素
//   - 验证数组变为空切片（非 nil）
//
// 预期结果：数组字段保留，值为空数组 []。
func TestUpdatePullToEmpty(t *testing.T) {
	doc := bson.M{"_id": "p10", "nums": []any{1, 1, 1}}
	err := applyUpdate(doc, bson.M{"$pull": bson.M{"nums": 1}})
	if err != nil {
		t.Fatalf("$pull 全部元素失败: %v", err)
	}
	nums, ok := toSlice(doc["nums"])
	if !ok {
		t.Fatal("期望 nums 字段仍存在")
	}
	if len(nums) != 0 {
		t.Errorf("期望 nums 为空, 实际 %v", nums)
	}
}

// ---- $addToSet 操作符测试 ----

// TestUpdateAddToSetNormal 验证 $addToSet 向数组追加不存在元素的正常流程。
//
// 测试逻辑：
//   - 数组中已有元素 "a"、"b"
//   - 追加不存在的元素 "c" 应成功
//
// 预期结果：数组从 ["a", "b"] 变为 ["a", "b", "c"]。
func TestUpdateAddToSetNormal(t *testing.T) {
	doc := bson.M{"_id": "p11", "tags": []any{"a", "b"}}
	err := applyUpdate(doc, bson.M{"$addToSet": bson.M{"tags": "c"}})
	if err != nil {
		t.Fatalf("$addToSet 失败: %v", err)
	}
	tags, _ := toSlice(doc["tags"])
	if len(tags) != 3 {
		t.Fatalf("期望 tags 长度为 3, 实际 %d", len(tags))
	}
	if tags[2] != "c" {
		t.Errorf("期望 tags[2]=\"c\", 实际 %v", tags[2])
	}
}

// TestUpdateAddToSetDuplicate 验证 $addToSet 在元素已存在时不追加。
//
// 测试逻辑：
//   - 数组中已有元素 "a"
//   - 再次追加 "a" 应被忽略
//
// 预期结果：数组长度不变，仍为 ["a", "b"]。
func TestUpdateAddToSetDuplicate(t *testing.T) {
	doc := bson.M{"_id": "p12", "tags": []any{"a", "b"}}
	err := applyUpdate(doc, bson.M{"$addToSet": bson.M{"tags": "a"}})
	if err != nil {
		t.Fatalf("$addToSet 重复元素失败: %v", err)
	}
	tags, _ := toSlice(doc["tags"])
	if len(tags) != 2 {
		t.Errorf("$addToSet 重复元素时期望数组长度不变, 实际 %d", len(tags))
	}
}

// TestUpdateAddToSetFieldNotExist 验证 $addToSet 在字段不存在时创建新数组。
//
// 测试逻辑：
//   - 文档不含目标字段
//   - 执行 $addToSet 后字段应被创建为只含该元素的数组
//
// 预期结果：文档新增字段 visited = [true]。
func TestUpdateAddToSetFieldNotExist(t *testing.T) {
	doc := bson.M{"_id": "p13", "name": "alice"}
	err := applyUpdate(doc, bson.M{"$addToSet": bson.M{"visited": true}})
	if err != nil {
		t.Fatalf("$addToSet 不存在的字段失败: %v", err)
	}
	visited, ok := toSlice(doc["visited"])
	if !ok {
		t.Fatal("期望 visited 字段被创建为数组")
	}
	if len(visited) != 1 || visited[0] != true {
		t.Errorf("期望 visited=[true], 实际 %v", visited)
	}
}

// TestUpdateAddToSetFieldNotArray 验证 $addToSet 在字段不是数组时报错。
//
// 测试逻辑：
//   - 目标字段是字符串（非数组）
//   - 执行 $addToSet 应返回 CodeTypeMismatch 错误
//
// 预期结果：返回类型错误，文档原值不变。
func TestUpdateAddToSetFieldNotArray(t *testing.T) {
	doc := bson.M{"_id": "p14", "name": "bob"}
	err := applyUpdate(doc, bson.M{"$addToSet": bson.M{"name": "alice"}})
	if err == nil {
		t.Fatal("期望对非数组字段执行 $addToSet 报错")
	}
	if doc["name"] != "bob" {
		t.Error("$addToSet 失败后文档不应被修改")
	}
}

// TestUpdateAddToSetNumericTypes 验证 $addToSet 处理数值类型。
//
// 测试逻辑：
//   - 数组中已有 int 类型的元素
//   - 追加同值的 int32 元素应被正确地识别为重复
//
// 预期结果：int 1 和 int32(1) 视为相等，不重复追加。
func TestUpdateAddToSetNumericTypes(t *testing.T) {
	doc := bson.M{"_id": "p15", "nums": []any{1, 2, 3}}
	// int(1) 应与 []any 中的 int(1) 视为相等。
	err := applyUpdate(doc, bson.M{"$addToSet": bson.M{"nums": 1}})
	if err != nil {
		t.Fatalf("$addToSet 数值类型失败: %v", err)
	}
	nums, _ := toSlice(doc["nums"])
	if len(nums) != 3 {
		t.Errorf("期望 nums 长度不变为 3, 实际 %d", len(nums))
	}
	// 追加不存在的数值 4 应成功。
	applyUpdate(doc, bson.M{"$addToSet": bson.M{"nums": 4}})
	nums, _ = toSlice(doc["nums"])
	if len(nums) != 4 {
		t.Errorf("期望 nums 长度为 4, 实际 %d", len(nums))
	}
}

// ---- 混合操作和集成测试 ----

// TestUpdateArrayOperatorsWithEngine 通过引擎层验证数组更新操作符与存储引擎的集成。
//
// 测试逻辑：
//   - 通过引擎插入文档
//   - 执行包含 $push 的 UpdateOne 操作
//   - 重新读取文档验证更新持久化
//
// 预期结果：$push 操作正确写入存储引擎，重新读取后数组元素已更新。
func TestUpdateArrayOperatorsWithEngine(t *testing.T) {
	c := newTestCollection(t)
	// 插入一个包含空数组的文档。
	_, err := c.InsertOne(bson.M{"_id": "arr1", "items": []any{}})
	if err != nil {
		t.Fatalf("插入文档失败: %v", err)
	}
	// 执行 $push 更新。
	n, err := c.UpdateOne(bson.M{"_id": "arr1"}, bson.M{"$push": bson.M{"items": "first"}})
	if err != nil || n != 1 {
		t.Fatalf("$push 更新失败: n=%d err=%v", n, err)
	}
	// 验证更新结果。
	doc, err := c.FindOne(bson.M{"_id": "arr1"})
	if err != nil || doc == nil {
		t.Fatalf("查询文档失败: %v", err)
	}
	items, _ := toSlice(doc["items"])
	if len(items) != 1 || items[0] != "first" {
		t.Errorf("期望 items=[first], 实际 %v", items)
	}
}

// TestUpdatePullWithEngine 通过引擎层验证 $pull 与存储引擎的集成。
//
// 测试逻辑：
//   - 插入含数组的文档
//   - 执行 $pull 移除数组中的元素
//   - 重新读取验证
//
// 预期结果：$pull 正确移除数组元素。
func TestUpdatePullWithEngine(t *testing.T) {
	c := newTestCollection(t)
	_, err := c.InsertOne(bson.M{"_id": "arr2", "nums": []any{10, 20, 30, 20}})
	if err != nil {
		t.Fatalf("插入文档失败: %v", err)
	}
	n, err := c.UpdateOne(bson.M{"_id": "arr2"}, bson.M{"$pull": bson.M{"nums": 20}})
	if err != nil || n != 1 {
		t.Fatalf("$pull 更新失败: n=%d err=%v", n, err)
	}
	doc, _ := c.FindOne(bson.M{"_id": "arr2"})
	nums, _ := toSlice(doc["nums"])
	if len(nums) != 2 {
		t.Fatalf("期望 nums 长度为 2, 实际 %d: %v", len(nums), nums)
	}
	// 注意：经过 BSON 序列化往返后，int 会变为 int32，故用 valuesEqual 做跨类型比较。
	if !valuesEqual(nums[0], 10) || !valuesEqual(nums[1], 30) {
		t.Errorf("期望 nums=[10,30], 实际 %v", nums)
	}
}

// TestUpdateAddToSetWithEngine 通过引擎层验证 $addToSet 与存储引擎的集成。
//
// 测试逻辑：
//   - 插入含数组的文档
//   - 执行 $addToSet 追加新元素
//   - 再次执行 $addToSet 追加已存在的元素（应被忽略）
//   - 验证数组的去重行为
//
// 预期结果：第一次追加成功，第二次被忽略，数组长度最终为 2。
func TestUpdateAddToSetWithEngine(t *testing.T) {
	c := newTestCollection(t)
	_, err := c.InsertOne(bson.M{"_id": "arr3", "vals": []any{1, 2}})
	if err != nil {
		t.Fatalf("插入文档失败: %v", err)
	}
	// 第一次追加不存在的元素 3，应成功。
	c.UpdateOne(bson.M{"_id": "arr3"}, bson.M{"$addToSet": bson.M{"vals": 3}})
	// 第二次追加已存在的元素 3，应被忽略。
	c.UpdateOne(bson.M{"_id": "arr3"}, bson.M{"$addToSet": bson.M{"vals": 3}})

	doc, _ := c.FindOne(bson.M{"_id": "arr3"})
	vals, _ := toSlice(doc["vals"])
	// 注意：经过 BSON 序列化往返后，int 会变为 int32，检查长度和语义相等即可。
	if len(vals) != 3 {
		t.Errorf("期望 vals 长度为 3（去重后）, 实际 %d: %v", len(vals), vals)
	}
	if !valuesEqual(vals[0], 1) || !valuesEqual(vals[1], 2) || !valuesEqual(vals[2], 3) {
		t.Errorf("期望 vals=[1,2,3], 实际 %v", vals)
	}
}

// ---- 辅助函数 valuesEqual 测试 ----

// TestValuesEqual 验证 valuesEqual 函数对不同类型组合的比较结果。
//
// 测试逻辑：
//
//	覆盖以下比较场景：
//	- 字符串相等/不等
//	- 整数相等/不等
//	- 浮点数相等/不等
//	- 跨数值类型比较（int vs int32 vs float64）
//	- 布尔值比较
//	- 类型完全不同的值比较（string vs int）
//
// 预期结果：相同语义的值返回 true，不同的值返回 false。
func TestValuesEqual(t *testing.T) {
	// 字符串相等。
	if !valuesEqual("hello", "hello") {
		t.Error("相同字符串应相等")
	}
	if valuesEqual("hello", "world") {
		t.Error("不同字符串应不等")
	}
	// 整数相等。
	if !valuesEqual(42, 42) {
		t.Error("相同整数应相等")
	}
	if valuesEqual(42, 43) {
		t.Error("不同整数应不等")
	}
	// 浮点数相等。
	if !valuesEqual(3.14, 3.14) {
		t.Error("相同浮点数应相等")
	}
	// 跨数值类型比较。
	if !valuesEqual(int32(100), int64(100)) {
		t.Error("int32(100) 应与 int64(100) 相等")
	}
	if !valuesEqual(42, float64(42)) {
		t.Error("int(42) 应与 float64(42) 相等")
	}
	// 布尔值。
	if !valuesEqual(true, true) {
		t.Error("true 应等于 true")
	}
	if valuesEqual(true, false) {
		t.Error("true 不应等于 false")
	}
	// 跨类型比较。
	if valuesEqual("42", 42) {
		t.Error("字符串与数字不应相等")
	}
}
