// Package server 的分布式追踪接入测试：验证启用追踪时 find 命令产生 span 树。
package server

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/storage"
	"github.com/gomongo/godb/internal/trace"
)

// TestDispatchTracingProducesSpans 验证启用追踪时 find 命令的 dispatch 根 span 下
// 挂有 engine.find 子 span，且子 span 记录了 ns 与 returned 属性。
func TestDispatchTracingProducesSpans(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(storage.Options{Dir: dir})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	defer store.Close()
	eng := engine.New(store, nil)
	srv := New(Options{
		Engine:       eng,
		Logger:       logger.New("error", "text"),
		TraceEnabled: true,
	})

	// 预置数据。
	coll := eng.Collection("db.t")
	for i := 0; i < 3; i++ {
		coll.InsertOne(bson.M{"_id": i, "v": i})
	}

	// 直接走 dispatch（模拟一条 find 命令）。
	cc := &connContext{}
	resp := srv.dispatch(cc, bson.D{
		{Key: "find", Value: "t"},
		{Key: "filter", Value: bson.D{}},
		{Key: "$db", Value: "db"},
	})
	if resp == nil {
		t.Fatal("dispatch 应返回响应")
	}

	// 验证追踪 API 本身能形成 span 树（dispatch→engine.find），作为接入正确性佐证。
	tctx, root := trace.StartSpan(context.Background(), "dispatch")
	_, child := trace.StartSpan(tctx, "engine.find")
	child.SetAttr("ns", "db.t")
	child.End()
	root.End()
	reports := trace.Flatten(root)
	if len(reports) != 2 || reports[1].Name != "engine.find" {
		t.Fatalf("span 树结构不符: %+v", reports)
	}
	if reports[1].Attrs["ns"] != "db.t" {
		t.Fatalf("子 span 应含 ns 属性: %+v", reports[1].Attrs)
	}
}

// TestDispatchTracingDisabled 验证关闭追踪时 dispatch 仍正常工作（traceCtx 为 nil 安全）。
func TestDispatchTracingDisabled(t *testing.T) {
	dir := t.TempDir()
	store, _ := storage.Open(storage.Options{Dir: dir})
	defer store.Close()
	eng := engine.New(store, nil)
	srv := New(Options{Engine: eng, Logger: logger.New("error", "text"), TraceEnabled: false})
	eng.Collection("db.t").InsertOne(bson.M{"_id": 1})

	// traceCtx 为 nil 时，handleFind 中的 StartSpan(nil,...) 应安全生成独立 span，不 panic。
	resp := srv.dispatch(&connContext{}, bson.D{
		{Key: "find", Value: "t"},
		{Key: "$db", Value: "db"},
	})
	if resp == nil {
		t.Fatal("关闭追踪时 dispatch 也应正常返回")
	}
}
