// Package engine 的文档解码缓存单元测试。
//
// 覆盖：命中复用、原始字节变更导致的失效（防陈旧）、主动失效、LRU 淘汰、
// 未启用时的透明直解、并发安全，以及经引擎 Count 的端到端一致性。
package engine

import (
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// mustMarshal 序列化文档，失败即致命。
func mustMarshal(t *testing.T, doc bson.M) []byte {
	t.Helper()
	raw, err := bson.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	return raw
}

// TestDocCacheHitReuse 验证相同 key + 相同字节命中缓存并复用同一解码实例。
func TestDocCacheHitReuse(t *testing.T) {
	dc := NewDocCache(8)
	raw := mustMarshal(t, bson.M{"_id": 1, "v": 10})

	doc1, err := dc.GetOrDecode("k1", raw)
	if err != nil {
		t.Fatalf("首次解码失败: %v", err)
	}
	doc2, err := dc.GetOrDecode("k1", raw)
	if err != nil {
		t.Fatalf("二次解码失败: %v", err)
	}
	// 命中应返回同一 map 实例（复用）。
	if &doc1 == nil || len(doc1) == 0 {
		t.Fatal("解码结果异常")
	}
	// 通过修改探测是否为同一底层 map（仅测试内部行为，生产代码不得修改共享文档）。
	doc1["__probe"] = true
	if _, ok := doc2["__probe"]; !ok {
		t.Error("命中应复用同一解码实例")
	}
	hits, misses, _ := dc.Stats()
	if hits != 1 || misses != 1 {
		t.Errorf("统计应为 1 命中 1 未命中，实际 hits=%d misses=%d", hits, misses)
	}
}

// TestDocCacheInvalidateOnBytesChange 验证原始字节变化时不复用陈旧解码结果（正确性关键）。
func TestDocCacheInvalidateOnBytesChange(t *testing.T) {
	dc := NewDocCache(8)
	raw1 := mustMarshal(t, bson.M{"_id": 1, "v": 10})
	raw2 := mustMarshal(t, bson.M{"_id": 1, "v": 20}) // 同 key，内容变化

	doc1, _ := dc.GetOrDecode("k1", raw1)
	if v, _ := toNumber(doc1["v"]); v != 10 {
		t.Fatalf("首次值应为 10，实际 %v", doc1["v"])
	}
	// 字节已变：应重新解码为新值，而非返回陈旧的 10。
	doc2, _ := dc.GetOrDecode("k1", raw2)
	if v, _ := toNumber(doc2["v"]); v != 20 {
		t.Fatalf("字节变化后应返回新值 20，实际 %v", doc2["v"])
	}
}

// TestDocCacheInvalidate 验证主动失效后重新解码。
func TestDocCacheInvalidate(t *testing.T) {
	dc := NewDocCache(8)
	raw := mustMarshal(t, bson.M{"_id": 1})
	dc.GetOrDecode("k1", raw)
	dc.Invalidate("k1")
	_, _, size := dc.Stats()
	if size != 0 {
		t.Errorf("失效后缓存应为空，实际 size=%d", size)
	}
	// 失效不存在的 key 应安全无操作。
	dc.Invalidate("nope")
}

// TestDocCacheLRUEviction 验证超容量时淘汰最久未用条目。
func TestDocCacheLRUEviction(t *testing.T) {
	dc := NewDocCache(2)
	dc.GetOrDecode("k1", mustMarshal(t, bson.M{"a": 1}))
	dc.GetOrDecode("k2", mustMarshal(t, bson.M{"a": 2}))
	// 访问 k1 使其最近使用。
	dc.GetOrDecode("k1", mustMarshal(t, bson.M{"a": 1}))
	// 插入 k3，应淘汰最久未用的 k2。
	dc.GetOrDecode("k3", mustMarshal(t, bson.M{"a": 3}))

	_, _, size := dc.Stats()
	if size != 2 {
		t.Fatalf("容量 2，size 应为 2，实际 %d", size)
	}
	// k2 应已被淘汰：再次访问为未命中。
	beforeHits, beforeMiss, _ := dc.Stats()
	dc.GetOrDecode("k2", mustMarshal(t, bson.M{"a": 2}))
	afterHits, afterMiss, _ := dc.Stats()
	if afterHits != beforeHits || afterMiss != beforeMiss+1 {
		t.Error("k2 应已被 LRU 淘汰（再次访问为未命中）")
	}
}

// TestDocCacheDisabled 验证容量<=0 时透明直解、不缓存。
func TestDocCacheDisabled(t *testing.T) {
	dc := NewDocCache(0)
	raw := mustMarshal(t, bson.M{"v": 1})
	doc, err := dc.GetOrDecode("k", raw)
	if err != nil || doc["v"] == nil {
		t.Fatalf("未启用缓存应直解成功: %v", err)
	}
	hits, misses, size := dc.Stats()
	if hits != 0 || misses != 0 || size != 0 {
		t.Errorf("未启用缓存统计应为 0: %d %d %d", hits, misses, size)
	}
	// nil 接收者也应安全（直解）。
	var nilDC *DocCache
	if _, err := nilDC.GetOrDecode("k", raw); err != nil {
		t.Errorf("nil DocCache 应直解: %v", err)
	}
	nilDC.Invalidate("k") // 不 panic
}

// TestDocCacheDecodeError 验证非法字节返回解码错误。
func TestDocCacheDecodeError(t *testing.T) {
	dc := NewDocCache(4)
	if _, err := dc.GetOrDecode("k", []byte("not-bson")); err == nil {
		t.Error("非法字节应返回解码错误")
	}
}

// TestDocCacheConcurrent 验证并发读写缓存安全（配合 -race）。
func TestDocCacheConcurrent(t *testing.T) {
	dc := NewDocCache(64)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				id := (g + i) % 32
				key := "k" + itoaEngine(id)
				raw := mustMarshal(t, bson.M{"k": id})
				if _, err := dc.GetOrDecode(key, raw); err != nil {
					t.Errorf("并发解码失败: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

// itoaEngine 是测试用的极简整数转字符串。
func itoaEngine(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// TestCountWithDocCacheEndToEnd 验证启用文档缓存后 Count 结果正确、且写操作后不返回陈旧计数。
func TestCountWithDocCacheEndToEnd(t *testing.T) {
	c := newTestCollection(t)
	c.engine.EnableDocCache(1000)
	for i := 0; i < 30; i++ {
		c.InsertOne(bson.M{"_id": i, "cat": i % 3})
	}
	// 首次计数（填充缓存）。
	if n, _ := c.Count(bson.M{"cat": 1}); n != 10 {
		t.Fatalf("首次计数应为 10，实际 %d", n)
	}
	// 二次计数（命中缓存），结果应一致。
	if n, _ := c.Count(bson.M{"cat": 1}); n != 10 {
		t.Fatalf("缓存命中计数应仍为 10，实际 %d", n)
	}
	// 更新一条 cat=1 的文档为 cat=2：缓存应失效并反映新值。
	if _, err := c.UpdateOne(bson.M{"_id": 1}, bson.M{"$set": bson.M{"cat": 2}}); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if n, _ := c.Count(bson.M{"cat": 1}); n != 9 {
		t.Fatalf("更新后 cat=1 计数应为 9，实际 %d", n)
	}
	// 删除一条 cat=2 文档：计数应反映删除。
	if _, err := c.DeleteOne(bson.M{"_id": 2}); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if n, _ := c.Count(bson.M{"cat": 2}); n != 10 {
		// 原 cat=2 有 10 条（i%3==2: 2,5,...,29），_id=1 更新加入 → 11，删除 _id=2 → 10。
		t.Fatalf("删除后 cat=2 计数应为 10，实际 %d", n)
	}
}
