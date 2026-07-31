// Package engine 的查询计划缓存单元测试。
//
// 覆盖：缓存未启用的透明回退、命中/未命中统计、LRU 淘汰、相同过滤复用编译结果、
// 以及与引擎查询路径的集成正确性。
package engine

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// TestPlanCacheDisabled 验证容量<=0 时缓存不生效（Get 恒未命中）。
func TestPlanCacheDisabled(t *testing.T) {
	pc := NewPlanCache(0)
	if _, _, ok := pc.Get(123); ok {
		t.Error("未启用缓存时 Get 应恒未命中")
	}
	// Set 应为无操作，不 panic。
	pc.Set(123, nil, nil)
	hits, misses, size := pc.Stats()
	if hits != 0 || misses != 0 || size != 0 {
		t.Errorf("未启用缓存统计应为 0: %d %d %d", hits, misses, size)
	}
}

// TestPlanCacheHitMiss 验证命中/未命中统计与复用。
func TestPlanCacheHitMiss(t *testing.T) {
	pc := NewPlanCache(4)
	m, err := compileFilter(bson.M{"a": 1})
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	// 首次未命中。
	if _, _, ok := pc.Get(1); ok {
		t.Error("首次应未命中")
	}
	pc.Set(1, m, nil)
	// 再次命中。
	got, gerr, ok := pc.Get(1)
	if !ok || got != m || gerr != nil {
		t.Errorf("应命中且返回同一 matcher: ok=%v", ok)
	}
	hits, misses, size := pc.Stats()
	if hits != 1 || misses != 1 || size != 1 {
		t.Errorf("统计异常: hits=%d misses=%d size=%d", hits, misses, size)
	}
}

// TestPlanCacheLRUEviction 验证超过容量时淘汰最久未用条目。
func TestPlanCacheLRUEviction(t *testing.T) {
	pc := NewPlanCache(2)
	m1, _ := compileFilter(bson.M{"a": 1})
	m2, _ := compileFilter(bson.M{"b": 1})
	m3, _ := compileFilter(bson.M{"c": 1})

	pc.Set(1, m1, nil)
	pc.Set(2, m2, nil)
	// 访问 1，使其成为最近使用；此时最久未用是 2。
	pc.Get(1)
	// 插入 3，应淘汰 2。
	pc.Set(3, m3, nil)

	if _, _, ok := pc.Get(2); ok {
		t.Error("键 2 应被 LRU 淘汰")
	}
	if _, _, ok := pc.Get(1); !ok {
		t.Error("键 1 应仍在缓存")
	}
	if _, _, ok := pc.Get(3); !ok {
		t.Error("键 3 应在缓存")
	}
}

// TestPlanCacheSetUpdatesExisting 验证对已存在键的 Set 更新值而非新增。
func TestPlanCacheSetUpdatesExisting(t *testing.T) {
	pc := NewPlanCache(4)
	m1, _ := compileFilter(bson.M{"a": 1})
	m2, _ := compileFilter(bson.M{"a": 2})
	pc.Set(1, m1, nil)
	pc.Set(1, m2, nil) // 相同键更新
	got, _, _ := pc.Get(1)
	if got != m2 {
		t.Error("相同键 Set 应更新为新值")
	}
	_, _, size := pc.Stats()
	if size != 1 {
		t.Errorf("相同键不应新增条目，size=%d", size)
	}
}

// TestEngineCompileFilterWithCache 验证引擎集成：启用缓存后相同过滤命中缓存，结果正确。
func TestEngineCompileFilterWithCache(t *testing.T) {
	c := newTestCollection(t)
	c.engine.EnablePlanCache(16)
	for i := 0; i < 10; i++ {
		c.InsertOne(bson.M{"_id": i, "cat": i % 2})
	}

	// 重复相同过滤查询，验证结果稳定且缓存命中数增长。
	for i := 0; i < 5; i++ {
		docs, err := c.Find(bson.M{"cat": 1}, 0)
		if err != nil || len(docs) != 5 {
			t.Fatalf("查询异常: err=%v n=%d", err, len(docs))
		}
	}
	hits, _, _ := c.engine.planCache.Stats()
	if hits < 1 {
		t.Errorf("重复查询应产生缓存命中，hits=%d", hits)
	}
}

// TestEngineCompileFilterWithCacheDisabled 验证未启用缓存时查询仍正确（透明回退）。
func TestEngineCompileFilterWithCacheDisabled(t *testing.T) {
	c := newTestCollection(t)
	// 默认未启用 planCache。
	if c.engine.planCache != nil {
		t.Fatal("默认不应启用 planCache")
	}
	c.InsertOne(bson.M{"_id": 1, "v": 1})
	docs, err := c.Find(bson.M{"v": 1}, 0)
	if err != nil || len(docs) != 1 {
		t.Fatalf("未启用缓存查询异常: err=%v n=%d", err, len(docs))
	}
}

// TestFilterHashStable 验证相同 filter 的哈希稳定、不同 filter 大多不同。
func TestFilterHashStable(t *testing.T) {
	h1 := filterHash(bson.M{"a": 1})
	h2 := filterHash(bson.M{"a": 1})
	if h1 != h2 {
		t.Error("相同 filter 哈希应稳定")
	}
	h3 := filterHash(bson.M{"a": 2})
	if h1 == h3 {
		t.Error("不同 filter 哈希应大概率不同")
	}
}
