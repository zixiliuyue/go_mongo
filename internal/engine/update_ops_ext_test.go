// Package engine 的新增更新操作符测试：$mul / $min / $max / $rename / $pop。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// applyUpd 对文档应用更新操作并返回错误，便于逐项断言。
func applyUpd(t *testing.T, doc, update bson.M) {
	t.Helper()
	if err := applyUpdate(doc, update); err != nil {
		t.Fatalf("applyUpdate 失败: %v", err)
	}
}

// TestUpdateMul 验证 $mul 数值相乘及字段缺失按 0 处理。
func TestUpdateMul(t *testing.T) {
	doc := bson.M{"price": 10.0}
	applyUpd(t, doc, bson.M{"$mul": bson.M{"price": 2}})
	if doc["price"] != 20.0 {
		t.Errorf("期望 price=20，实际 %v", doc["price"])
	}
	// 字段缺失：结果为 0。
	doc2 := bson.M{}
	applyUpd(t, doc2, bson.M{"$mul": bson.M{"x": 5}})
	if doc2["x"] != float64(0) {
		t.Errorf("缺失字段 $mul 应为 0，实际 %v", doc2["x"])
	}
}

// TestUpdateMinMax 验证 $min/$max 的条件更新语义。
func TestUpdateMinMax(t *testing.T) {
	doc := bson.M{"lo": 10.0, "hi": 10.0}
	// $min：更小才更新。
	applyUpd(t, doc, bson.M{"$min": bson.M{"lo": 5}})
	if doc["lo"] != 5 {
		t.Errorf("$min 应更新为更小值 5，实际 %v", doc["lo"])
	}
	applyUpd(t, doc, bson.M{"$min": bson.M{"lo": 8}})
	if doc["lo"] != 5 {
		t.Errorf("$min 不应更新为更大值，仍应为 5，实际 %v", doc["lo"])
	}
	// $max：更大才更新。
	applyUpd(t, doc, bson.M{"$max": bson.M{"hi": 20}})
	if doc["hi"] != 20 {
		t.Errorf("$max 应更新为更大值 20，实际 %v", doc["hi"])
	}
	// 字段缺失：直接设置。
	doc2 := bson.M{}
	applyUpd(t, doc2, bson.M{"$max": bson.M{"new": 1}})
	if doc2["new"] != 1 {
		t.Errorf("$max 对缺失字段应直接设置，实际 %v", doc2["new"])
	}
}

// TestUpdateRename 验证 $rename 字段重命名。
func TestUpdateRename(t *testing.T) {
	doc := bson.M{"old": "v", "keep": 1}
	applyUpd(t, doc, bson.M{"$rename": bson.M{"old": "new"}})
	if _, exists := doc["old"]; exists {
		t.Error("$rename 后源字段应删除")
	}
	if doc["new"] != "v" {
		t.Errorf("$rename 后新字段应为 v，实际 %v", doc["new"])
	}
	// 源字段不存在：无操作、不报错。
	applyUpd(t, doc, bson.M{"$rename": bson.M{"nope": "x"}})
	if _, exists := doc["x"]; exists {
		t.Error("源字段不存在时 $rename 不应创建目标字段")
	}
}

// TestUpdatePop 验证 $pop 移除数组首/尾元素。
func TestUpdatePop(t *testing.T) {
	// 尾部弹出。
	doc := bson.M{"a": []any{1, 2, 3}}
	applyUpd(t, doc, bson.M{"$pop": bson.M{"a": 1}})
	if arr, _ := toSlice(doc["a"]); len(arr) != 2 || arr[len(arr)-1] != 2 {
		t.Errorf("$pop:1 应移除尾元素，实际 %v", doc["a"])
	}
	// 首部弹出。
	doc2 := bson.M{"a": []any{1, 2, 3}}
	applyUpd(t, doc2, bson.M{"$pop": bson.M{"a": -1}})
	if arr, _ := toSlice(doc2["a"]); len(arr) != 2 || arr[0] != 2 {
		t.Errorf("$pop:-1 应移除首元素，实际 %v", doc2["a"])
	}
	// 非法方向报错。
	if err := applyUpdate(bson.M{"a": []any{1}}, bson.M{"$pop": bson.M{"a": 2}}); err == nil {
		t.Error("$pop 非 1/-1 应报错")
	}
	// 非数组字段报错。
	if err := applyUpdate(bson.M{"a": 5}, bson.M{"$pop": bson.M{"a": 1}}); err == nil {
		t.Error("$pop 非数组字段应报错")
	}
}

// TestUpdateOpsEndToEnd 通过集合的 UpdateOne 验证新操作符端到端生效。
func TestUpdateOpsEndToEnd(t *testing.T) {
	coll := newTestCollection(t)
	if _, err := coll.InsertOne(bson.M{"_id": "x", "n": 10.0, "tags": []any{"a", "b"}}); err != nil {
		t.Fatalf("插入失败: %v", err)
	}
	if _, err := coll.UpdateOne(bson.M{"_id": "x"}, bson.M{"$mul": bson.M{"n": 3}, "$pop": bson.M{"tags": 1}}); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	got, _ := coll.FindOne(bson.M{"_id": "x"})
	if got["n"] != 30.0 {
		t.Errorf("端到端 $mul 期望 30，实际 %v", got["n"])
	}
	if arr, _ := toSlice(got["tags"]); len(arr) != 1 {
		t.Errorf("端到端 $pop 期望剩 1 元素，实际 %v", got["tags"])
	}
}
