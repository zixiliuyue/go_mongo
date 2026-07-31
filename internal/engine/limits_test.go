// Package engine 的文档大小限制测试（安全加固）。
package engine

import (
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestMaxDocumentSizeInsert 验证超过大小上限的文档插入被拒绝。
func TestMaxDocumentSizeInsert(t *testing.T) {
	c := newTestCollection(t)
	// 设置 1MB 上限便于构造超限文档。
	c.engine.SetMaxDocumentSizeMB(1)

	// 正常文档：应插入成功。
	if _, err := c.InsertOne(bson.M{"_id": 1, "v": "small"}); err != nil {
		t.Fatalf("正常文档应插入成功: %v", err)
	}

	// 超限文档：构造一个约 2MB 的字符串字段。
	big := strings.Repeat("x", 2*1024*1024)
	_, err := c.InsertOne(bson.M{"_id": 2, "v": big})
	if err == nil {
		t.Fatal("超过大小上限的文档应被拒绝")
	}
	// 超限文档不应写入。
	if docs, _ := c.Find(bson.M{"_id": 2}, 0); len(docs) != 0 {
		t.Fatal("被拒绝的文档不应写入")
	}
}

// TestMaxDocumentSizeUpdate 验证更新导致文档超限时被拒绝。
func TestMaxDocumentSizeUpdate(t *testing.T) {
	c := newTestCollection(t)
	c.engine.SetMaxDocumentSizeMB(1)
	c.InsertOne(bson.M{"_id": 1, "v": "small"})

	big := strings.Repeat("y", 2*1024*1024)
	_, err := c.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"v": big}})
	if err == nil {
		t.Fatal("更新到超限大小应被拒绝")
	}
}

// TestMaxDocumentSizeDisabled 验证未设置限制时不拦截大文档。
func TestMaxDocumentSizeDisabled(t *testing.T) {
	c := newTestCollection(t)
	c.engine.SetMaxDocumentSizeMB(0) // 关闭限制
	big := strings.Repeat("z", 2*1024*1024)
	if _, err := c.InsertOne(bson.M{"_id": 1, "v": big}); err != nil {
		t.Fatalf("未启用限制时大文档应可插入: %v", err)
	}
}

// TestCheckDocSizeBoundary 验证边界值：恰好等于上限应通过，超过 1 字节应拒绝。
func TestCheckDocSizeBoundary(t *testing.T) {
	e := &Engine{}
	e.SetMaxDocumentSizeMB(1) // 1MB = 1048576 字节
	if err := e.checkDocSize(1024 * 1024); err != nil {
		t.Fatalf("恰好等于上限应通过: %v", err)
	}
	if err := e.checkDocSize(1024*1024 + 1); err == nil {
		t.Fatal("超过上限 1 字节应拒绝")
	}
	// 关闭限制后任意大小通过。
	e.SetMaxDocumentSizeMB(0)
	if err := e.checkDocSize(100 * 1024 * 1024); err != nil {
		t.Fatalf("关闭限制后应通过: %v", err)
	}
}

// TestEngineHealthCheck 验证引擎健康检查返回结构化状态。
func TestEngineHealthCheck(t *testing.T) {
	c := newTestCollection(t)
	c.engine.EnablePlanCache(16)
	c.engine.EnableDocCache(16)

	if c.engine.HealthName() != "engine" {
		t.Fatalf("组件名应为 engine，实际 %s", c.engine.HealthName())
	}
	healthy, detail := c.engine.HealthCheck()
	if !healthy {
		t.Fatal("引擎存活应为 healthy")
	}
	if detail["role"] != "primary" {
		t.Fatalf("默认角色应为 primary，实际 %v", detail["role"])
	}
	if _, ok := detail["plan_cache"]; !ok {
		t.Fatal("启用计划缓存后 detail 应含 plan_cache")
	}
	if _, ok := detail["doc_cache"]; !ok {
		t.Fatal("启用文档缓存后 detail 应含 doc_cache")
	}

	// 降级为从节点后角色应变化。
	c.engine.Demote()
	_, detail = c.engine.HealthCheck()
	if detail["role"] != "secondary" {
		t.Fatalf("降级后角色应为 secondary，实际 %v", detail["role"])
	}
}
