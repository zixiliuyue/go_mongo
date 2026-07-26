package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestUpdateInvalidFilter 验证更新时非法过滤条件报错。
func TestUpdateInvalidFilter(t *testing.T) {
	c := newTestCollection(t)
	if _, err := c.UpdateOne(bson.M{"a": bson.M{"$bad": 1}}, bson.M{"$set": bson.M{"x": 1}}); err == nil {
		t.Error("期望非法过滤条件报错")
	}
}

// TestDeleteInvalidFilter 验证删除时非法过滤条件报错。
func TestDeleteInvalidFilter(t *testing.T) {
	c := newTestCollection(t)
	if _, err := c.DeleteMany(bson.M{"a": bson.M{"$bad": 1}}); err == nil {
		t.Error("期望非法过滤条件报错")
	}
}

// TestUpdateUnknownOperator 验证不支持的更新操作符报错。
func TestUpdateUnknownOperator(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "1", "v": 1})
	if _, err := c.UpdateOne(bson.M{"_id": "1"}, bson.M{"$mul": bson.M{"v": 2}}); err == nil {
		t.Error("期望不支持的更新操作符报错")
	}
}

// TestIncInvalidTypes 验证 $inc 类型错误场景。
func TestIncInvalidTypes(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "1", "name": "abc"})
	// 增量非数字。
	if _, err := c.UpdateOne(bson.M{"_id": "1"}, bson.M{"$inc": bson.M{"name": "x"}}); err == nil {
		t.Error("期望增量非数字报错")
	}
	// 目标字段非数字。
	if _, err := c.UpdateOne(bson.M{"_id": "1"}, bson.M{"$inc": bson.M{"name": 1}}); err == nil {
		t.Error("期望目标字段非数字报错")
	}
}

// TestUpdateOperatorBadArg 验证操作符参数非文档时报错。
func TestUpdateOperatorBadArg(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "1", "v": 1})
	if _, err := c.UpdateOne(bson.M{"_id": "1"}, bson.M{"$set": 123}); err == nil {
		t.Error("期望 $set 参数非文档报错")
	}
}

// TestObjectIDAsID 验证以 ObjectID 作为 _id 的存取。
func TestObjectIDAsID(t *testing.T) {
	c := newTestCollection(t)
	oid := primitive.NewObjectID()
	c.InsertOne(bson.M{"_id": oid, "v": 1})
	doc, err := c.FindOne(bson.M{"_id": oid})
	if err != nil || doc == nil {
		t.Fatalf("期望通过 ObjectID 找到文档: %v", err)
	}
}

// TestUpdateWithBsonD 验证更新参数为 bson.D 时（模拟线路协议解码结果）正常工作。
func TestUpdateWithBsonD(t *testing.T) {
	c := newTestCollection(t)
	c.InsertOne(bson.M{"_id": "1", "v": 1})
	// $set 的参数以 bson.D 提供。
	update := bson.M{"$set": bson.D{{Key: "v", Value: 42}}}
	n, err := c.UpdateOne(bson.M{"_id": "1"}, update)
	if err != nil || n != 1 {
		t.Fatalf("bson.D 参数更新失败: n=%d err=%v", n, err)
	}
	doc, _ := c.FindOne(bson.M{"_id": "1"})
	if doc["v"] != int32(42) {
		t.Errorf("期望 v=42, 实际 %v", doc["v"])
	}
}

// TestUpdateNoMatch 验证无匹配文档时返回 0。
func TestUpdateNoMatch(t *testing.T) {
	c := newTestCollection(t)
	n, err := c.UpdateOne(bson.M{"_id": "none"}, bson.M{"$set": bson.M{"x": 1}})
	if err != nil || n != 0 {
		t.Errorf("期望无匹配返回 0: n=%d err=%v", n, err)
	}
}
