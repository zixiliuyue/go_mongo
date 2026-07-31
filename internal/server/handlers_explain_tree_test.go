// Package server 的 explain 计划树增强测试。
package server

import (
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
)

// newExplainTestServer 构造带独立存储的服务器。
func newExplainTestServer(t *testing.T) *Server {
	t.Helper()
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return New(Options{Engine: engine.New(store, nil), Logger: logger.New("error", "text")})
}

// findNested 在 bson.D 中按 key 取值。
func findNested(d bson.D, key string) (any, bool) {
	for _, e := range d {
		if e.Key == key {
			return e.Value, true
		}
	}
	return nil, false
}

// TestExplainPlanTreeCollScan 验证 COLLSCAN 查询的 explain 含嵌套计划树与文本。
func TestExplainPlanTreeCollScan(t *testing.T) {
	srv := newExplainTestServer(t)
	coll := srv.engine.Collection("db.t")
	for i := 0; i < 10; i++ {
		coll.InsertOne(bson.M{"_id": i, "v": i})
	}

	resp := srv.dispatch(&connContext{}, bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "find", Value: "t"},
			{Key: "filter", Value: bson.D{{Key: "v", Value: bson.D{{Key: "$gte", Value: 5}}}}},
		}},
		{Key: "$db", Value: "db"},
	})

	qp, ok := findNested(resp, "queryPlanner")
	if !ok {
		t.Fatalf("响应应含 queryPlanner: %+v", resp)
	}
	qpDoc := qp.(bson.D)
	// winningPlan 应为嵌套树，根为 FILTER，其 inputStage 为 COLLSCAN。
	wp, _ := findNested(qpDoc, "winningPlan")
	wpDoc := wp.(bson.D)
	if stage, _ := findNested(wpDoc, "stage"); stage != engine.StageFilter {
		t.Fatalf("winningPlan 根应为 FILTER，实际 %v", stage)
	}
	input, ok := findNested(wpDoc, "inputStage")
	if !ok {
		t.Fatal("FILTER 应含 inputStage")
	}
	if stage, _ := findNested(input.(bson.D), "stage"); stage != engine.StageCollScan {
		t.Fatalf("inputStage 应为 COLLSCAN，实际 %v", stage)
	}
	// planTreeText 应为多行文本，含 FILTER 与 COLLSCAN。
	text, _ := findNested(qpDoc, "planTreeText")
	ts, _ := text.(string)
	if !strings.Contains(ts, "FILTER") || !strings.Contains(ts, "COLLSCAN") {
		t.Fatalf("planTreeText 应含 FILTER 与 COLLSCAN:\n%s", ts)
	}
}

// TestExplainPlanTreeIXScan 验证命中索引的 explain 计划树含 FETCH→IXSCAN 且带索引名。
func TestExplainPlanTreeIXScan(t *testing.T) {
	srv := newExplainTestServer(t)
	coll := srv.engine.Collection("db.t")
	if err := coll.CreateIndex("idx_age", []engine.IndexKey{{Field: "age", Order: 1}}); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	for i := 0; i < 10; i++ {
		coll.InsertOne(bson.M{"_id": i, "age": i})
	}

	resp := srv.dispatch(&connContext{}, bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "find", Value: "t"},
			{Key: "filter", Value: bson.D{{Key: "age", Value: 5}}},
		}},
		{Key: "$db", Value: "db"},
	})

	qp, _ := findNested(resp, "queryPlanner")
	qpDoc := qp.(bson.D)
	text, _ := findNested(qpDoc, "planTreeText")
	ts, _ := text.(string)
	if !strings.Contains(ts, "IXSCAN") || !strings.Contains(ts, "FETCH") {
		t.Fatalf("命中索引的 planTreeText 应含 FETCH 与 IXSCAN:\n%s", ts)
	}
	if !strings.Contains(ts, "idx_age") {
		t.Fatalf("planTreeText 应含命中的索引名 idx_age:\n%s", ts)
	}
}
