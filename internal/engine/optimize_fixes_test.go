// Package engine 针对本轮优化/修复的补充单元测试：
//   - TTL 线性回收的正确性（过期删除、新鲜保留、索引同步、从节点只读）；
//   - upsert 非法 update 的错误传播（修复此前静默吞错）；
//   - 引擎日志器注入（关键错误不再静默）。
package engine

import (
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

// TestReapTTLCorrectness 验证优化后的 reapTTL 正确删除过期文档、保留新鲜文档。
func TestReapTTLCorrectness(t *testing.T) {
	c := newTestCollection(t)
	if err := c.CreateTTLIndex("ttl_ts", IndexKey{Field: "ts", Order: 1}, 100); err != nil {
		t.Fatalf("建 TTL 索引失败: %v", err)
	}
	now := time.Now()
	// 过期文档（ts 远早于 cutoff）。
	c.InsertOne(bson.M{"_id": 1, "ts": now.Add(-2 * time.Hour)})
	c.InsertOne(bson.M{"_id": 2, "ts": now.Add(-3 * time.Hour)})
	// 新鲜文档。
	c.InsertOne(bson.M{"_id": 3, "ts": now})
	// 字段缺失：不过期。
	c.InsertOne(bson.M{"_id": 4, "other": 1})

	deleted, err := c.reapTTL("ts", 100, now)
	if err != nil {
		t.Fatalf("回收失败: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("应删除 2 条过期文档，实际 %d", deleted)
	}
	remaining, _ := c.Find(bson.M{}, 0)
	if len(remaining) != 2 {
		t.Fatalf("应剩余 2 条，实际 %d", len(remaining))
	}
	// 过期文档应删除，新鲜与缺字段文档保留。
	if docs, _ := c.Find(bson.M{"_id": 1}, 0); len(docs) != 0 {
		t.Error("过期文档 1 应被删除")
	}
	if docs, _ := c.Find(bson.M{"_id": 3}, 0); len(docs) != 1 {
		t.Error("新鲜文档 3 应保留")
	}
	if docs, _ := c.Find(bson.M{"_id": 4}, 0); len(docs) != 1 {
		t.Error("缺字段文档 4 应保留")
	}
}

// TestReapTTLEmptyCollection 验证空集合回收返回 0（边界）。
func TestReapTTLEmptyCollection(t *testing.T) {
	c := newTestCollection(t)
	deleted, err := c.reapTTL("ts", 100, time.Now())
	if err != nil || deleted != 0 {
		t.Fatalf("空集合回收应返回 0: deleted=%d err=%v", deleted, err)
	}
}

// TestReapTTLSecondaryReadOnly 验证从节点（secondary）不执行回收（写保护）。
func TestReapTTLSecondaryReadOnly(t *testing.T) {
	c := newTestCollection(t)
	c.CreateTTLIndex("ttl_ts", IndexKey{Field: "ts", Order: 1}, 100)
	now := time.Now()
	c.InsertOne(bson.M{"_id": 1, "ts": now.Add(-2 * time.Hour)})

	// 切换为从节点后回收应为空操作。
	c.engine.Demote()
	deleted, err := c.reapTTL("ts", 100, now)
	if err != nil || deleted != 0 {
		t.Fatalf("从节点不应回收: deleted=%d err=%v", deleted, err)
	}
	// 文档仍在。
	if docs, _ := c.engine.Collection(c.namespace).Find(bson.M{"_id": 1}, 0); len(docs) != 1 {
		t.Error("从节点回收不应删除文档")
	}
}

// TestUpsertInvalidUpdatePropagatesError 验证 upsert 遇非法 update 返回错误（修复静默吞错）。
func TestUpsertInvalidUpdatePropagatesError(t *testing.T) {
	// 非法：$inc 的参数不是文档。buildUpsertDoc 应返回错误。
	_, err := buildUpsertDoc(bson.M{"a": 1}, bson.M{"$inc": "not-a-doc"})
	if err == nil {
		t.Fatal("非法 update 的 buildUpsertDoc 应返回错误")
	}
}

// TestFindAndModifyUpsertInvalidUpdate 验证 findAndModify upsert 非法 update 返回错误。
func TestFindAndModifyUpsertInvalidUpdate(t *testing.T) {
	c := newTestCollection(t)
	_, err := c.FindAndModify(FindAndModifyOptions{
		Query:  bson.M{"_id": 100},
		Update: bson.M{"$inc": "bad"}, // 非法：$inc 参数应为文档
		Upsert: true,
	})
	if err == nil {
		t.Fatal("upsert 非法 update 应返回错误而非静默插入不完整文档")
	}
	// 不应产生残留文档。
	if docs, _ := c.Find(bson.M{"_id": 100}, 0); len(docs) != 0 {
		t.Error("非法 upsert 不应插入文档")
	}
}

// captureLogger 是记录日志调用的测试日志器。
type captureLogger struct {
	mu    sync.Mutex
	warns []string
	errs  []string
}

func (l *captureLogger) Warn(msg string, args ...any) {
	l.mu.Lock()
	l.warns = append(l.warns, msg)
	l.mu.Unlock()
}
func (l *captureLogger) Error(msg string, args ...any) {
	l.mu.Lock()
	l.errs = append(l.errs, msg)
	l.mu.Unlock()
}

// TestSetLoggerNilSafe 验证 SetLogger(nil) 回退为无操作日志，不影响运行。
func TestSetLoggerNilSafe(t *testing.T) {
	c := newTestCollection(t)
	c.engine.SetLogger(nil) // 应回退 nopEngineLogger
	if _, err := c.InsertOne(bson.M{"_id": 1}); err != nil {
		t.Fatalf("SetLogger(nil) 后插入应正常: %v", err)
	}
}

// TestSetLoggerInjected 验证注入的日志器被引擎持有（用于关键错误记录）。
func TestSetLoggerInjected(t *testing.T) {
	c := newTestCollection(t)
	lg := &captureLogger{}
	c.engine.SetLogger(lg)
	// 日志器应被 oplog 持有（后续落盘失败会记录）。
	if c.engine.oplog.logger == nil {
		t.Error("oplog 应持有注入的日志器")
	}
}
