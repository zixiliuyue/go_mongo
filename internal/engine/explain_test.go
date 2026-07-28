// Package engine 的 explain 查询计划测试。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestExplainCollScanPlan 验证无索引时 Explain 返回 COLLSCAN 计划与准确统计。
func TestExplainCollScanPlan(t *testing.T) {
	coll := newTestCollection(t)
	for _, d := range []bson.M{
		{"city": "bj", "age": 30},
		{"city": "bj", "age": 40},
		{"city": "sh", "age": 50},
	} {
		if _, err := coll.InsertOne(d); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}

	plan, err := coll.Explain(bson.M{"city": "bj"})
	if err != nil {
		t.Fatalf("Explain 失败: %v", err)
	}
	if plan.Stage != StageCollScan {
		t.Errorf("期望 COLLSCAN，实际 %s", plan.Stage)
	}
	if plan.DocsExamined != 3 {
		t.Errorf("期望 DocsExamined=3，实际 %d", plan.DocsExamined)
	}
	if plan.NReturned != 2 {
		t.Errorf("期望 NReturned=2，实际 %d", plan.NReturned)
	}
}

// TestExplainIXScanPlan 验证命中等值索引时 Explain 返回 IXSCAN 计划。
func TestExplainIXScanPlan(t *testing.T) {
	coll := newTestCollection(t)
	for _, d := range []bson.M{
		{"city": "bj", "age": 30},
		{"city": "bj", "age": 40},
		{"city": "sh", "age": 50},
	} {
		if _, err := coll.InsertOne(d); err != nil {
			t.Fatalf("插入失败: %v", err)
		}
	}
	if err := coll.CreateIndex("city_1", []IndexKey{{Field: "city", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}

	plan, err := coll.Explain(bson.M{"city": "bj"})
	if err != nil {
		t.Fatalf("Explain 失败: %v", err)
	}
	if plan.Stage != StageIXScan {
		t.Fatalf("期望 IXSCAN，实际 %s", plan.Stage)
	}
	if plan.IndexName != "city_1" {
		t.Errorf("期望 IndexName=city_1，实际 %q", plan.IndexName)
	}
	if plan.KeysExamined != 2 || plan.DocsExamined != 2 {
		t.Errorf("期望 KeysExamined=2 DocsExamined=2，实际 %d/%d", plan.KeysExamined, plan.DocsExamined)
	}
	if plan.NReturned != 2 {
		t.Errorf("期望 NReturned=2，实际 %d", plan.NReturned)
	}
}

// TestExplainInvalidFilter 验证非法过滤条件返回错误。
func TestExplainInvalidFilter(t *testing.T) {
	coll := newTestCollection(t)
	if _, err := coll.Explain(bson.M{"a": bson.M{"$bad": 1}}); err == nil {
		t.Error("期望非法过滤条件返回错误")
	}
}
