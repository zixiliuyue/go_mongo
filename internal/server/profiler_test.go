// Package server 的慢查询分析器测试。
//
// 覆盖：profiler 环形缓冲与级别过滤、setProfilingLevel/profile 命令、
// find system.profile 读取、按库过滤，以及非法级别报错。
package server

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// TestProfilerLevels 直接验证分析器的级别与阈值过滤逻辑。
func TestProfilerLevels(t *testing.T) {
	p := newProfiler()

	// 级别 0：不记录。
	p.record("test.c", "find", nil, 200*time.Millisecond)
	if len(p.query("")) != 0 {
		t.Fatal("级别 0 不应记录")
	}

	// 级别 1，阈值 100ms：仅记录慢命令。
	p.setLevel(profileSlow, 100)
	p.record("test.c", "fast", nil, 10*time.Millisecond)
	p.record("test.c", "slow", nil, 150*time.Millisecond)
	recs := p.query("")
	if len(recs) != 1 || recs[0]["op"] != "slow" {
		t.Fatalf("级别 1 应只记录慢命令: %v", recs)
	}

	// 级别 2：记录全部。
	p.setLevel(profileAll, 0)
	p.record("test.c", "any", nil, 1*time.Millisecond)
	if len(p.query("")) != 2 {
		t.Fatalf("级别 2 应记录全部: %d", len(p.query("")))
	}
}

// TestProfilerDBFilter 验证按数据库过滤 profile 记录。
func TestProfilerDBFilter(t *testing.T) {
	p := newProfiler()
	p.setLevel(profileAll, 0)
	p.record("db1.c", "find", nil, time.Millisecond)
	p.record("db2.c", "find", nil, time.Millisecond)
	if len(p.query("db1")) != 1 {
		t.Fatalf("db1 应有 1 条: %d", len(p.query("db1")))
	}
	if len(p.query("")) != 2 {
		t.Fatalf("全部应有 2 条: %d", len(p.query("")))
	}
}

// TestProfilerRingCapacity 验证环形缓冲超容量裁剪。
func TestProfilerRingCapacity(t *testing.T) {
	p := &profiler{level: profileAll, slowMS: 0, capacity: 3}
	for i := 0; i < 5; i++ {
		p.record("test.c", "find", nil, time.Millisecond)
	}
	if len(p.query("")) != 3 {
		t.Fatalf("容量 3 应保留 3 条: %d", len(p.query("")))
	}
}

// TestSetProfilingLevelCommand 验证 setProfilingLevel/profile 命令端到端工作。
func TestSetProfilingLevelCommand(t *testing.T) {
	s := newTestServer(t)

	// 设置级别 1、阈值 50ms。
	resp := s.DispatchCommand(bson.D{
		{Key: "setProfilingLevel", Value: 1}, {Key: "$db", Value: "test"}, {Key: "slowms", Value: 50},
	})
	if respValue(resp, "ok") != 1.0 {
		t.Fatalf("setProfilingLevel 应成功: %+v", resp)
	}
	if respValue(resp, "was") != int32(0) {
		t.Fatalf("旧级别应为 0: %+v", resp)
	}

	// 查询当前状态（level=-1）。
	q := s.DispatchCommand(bson.D{{Key: "profile", Value: -1}, {Key: "$db", Value: "test"}})
	if respValue(q, "was") != int32(1) || respValue(q, "slowms") != int32(50) {
		t.Fatalf("状态查询应返回 level=1 slowms=50: %+v", q)
	}
}

// TestProfileInvalidLevel 验证非法级别返回错误。
func TestProfileInvalidLevel(t *testing.T) {
	s := newTestServer(t)
	resp := s.DispatchCommand(bson.D{{Key: "setProfilingLevel", Value: 5}, {Key: "$db", Value: "test"}})
	if respValue(resp, "ok") != 0.0 {
		t.Fatalf("非法级别应报错: %+v", resp)
	}
}

// TestFindSystemProfile 验证开启全量分析后可通过 find system.profile 读取记录。
func TestFindSystemProfile(t *testing.T) {
	s := newTestServer(t)
	// 开启级别 2（记录全部命令）。
	s.DispatchCommand(bson.D{{Key: "setProfilingLevel", Value: 2}, {Key: "$db", Value: "test"}})

	// 执行一条会被记录的命令。
	s.DispatchCommand(bson.D{
		{Key: "insert", Value: "c"}, {Key: "$db", Value: "test"},
		{Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}}},
	})

	// 读取 system.profile。
	resp := s.DispatchCommand(bson.D{
		{Key: "find", Value: "system.profile"}, {Key: "$db", Value: "test"},
		{Key: "filter", Value: bson.D{}},
	})
	cursor := respValue(resp, "cursor").(bson.D)
	batch := respValue(cursor, "firstBatch").(bson.A)
	if len(batch) == 0 {
		t.Fatal("system.profile 应含至少一条记录")
	}
}
