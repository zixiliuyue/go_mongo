// Package server 的游标分页（cursor / getMore / killCursors）单元测试。
//
// 覆盖内容：
//   - find 结果超过 batchSize 时返回非零 cursor.id 与首批
//   - getMore 分批拉取剩余结果，耗尽后 id 归 0
//   - getMore 对不存在游标返回 CursorNotFound
//   - killCursors 删除活跃游标并区分 killed / notFound
//   - cursorManager 的空闲过期回收
package server

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/gomongo/godb/internal/errs"
)

// insertN 向指定集合插入 n 个带序号的文档，供分页测试构造数据。
func insertN(t *testing.T, s *Server, db, coll string, n int) {
	t.Helper()
	docs := make(bson.A, 0, n)
	for i := 0; i < n; i++ {
		docs = append(docs, bson.D{{Key: "i", Value: i}})
	}
	r := s.DispatchCommand(bson.D{
		{Key: "insert", Value: coll},
		{Key: "$db", Value: db},
		{Key: "documents", Value: docs},
	})
	if respValue(r, "n") != int32(n) {
		t.Fatalf("插入 %d 条失败: %+v", n, r)
	}
}

// findCursor 执行 find 并返回 cursor 子文档，便于断言 id 与批次。
func findCursor(t *testing.T, s *Server, cmd bson.D) bson.D {
	t.Helper()
	r := s.DispatchCommand(cmd)
	cursor, ok := respValue(r, "cursor").(bson.D)
	if !ok {
		t.Fatalf("期望返回 cursor: %+v", r)
	}
	return cursor
}

// TestFindReturnsCursorWhenBatchExceeded 验证结果超过 batchSize 时返回非零游标。
func TestFindReturnsCursorWhenBatchExceeded(t *testing.T) {
	s := newTestServer(t)
	insertN(t, s, "test", "c", 10)

	cursor := findCursor(t, s, bson.D{
		{Key: "find", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "batchSize", Value: 4},
	})

	if respValue(cursor, "id").(int64) == 0 {
		t.Error("结果超过 batchSize，期望非零 cursor.id")
	}
	batch := respValue(cursor, "firstBatch").(bson.A)
	if len(batch) != 4 {
		t.Errorf("期望首批 4 条, 实际 %d", len(batch))
	}
}

// TestFindNoCursorWhenAllFit 验证结果不超过 batchSize 时 cursor.id 为 0。
func TestFindNoCursorWhenAllFit(t *testing.T) {
	s := newTestServer(t)
	insertN(t, s, "test", "c", 3)

	cursor := findCursor(t, s, bson.D{
		{Key: "find", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "batchSize", Value: 10},
	})
	if respValue(cursor, "id").(int64) != 0 {
		t.Error("结果一次返回完毕，期望 cursor.id=0")
	}
}

// TestGetMorePagination 验证 getMore 分批拉取直至耗尽。
func TestGetMorePagination(t *testing.T) {
	s := newTestServer(t)
	insertN(t, s, "test", "c", 10)

	cursor := findCursor(t, s, bson.D{
		{Key: "find", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "batchSize", Value: 4},
	})
	id := respValue(cursor, "id").(int64)

	// 第二批：4 条，游标仍存活。
	r2 := s.DispatchCommand(bson.D{
		{Key: "getMore", Value: id},
		{Key: "collection", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "batchSize", Value: 4},
	})
	c2 := respValue(r2, "cursor").(bson.D)
	if len(respValue(c2, "nextBatch").(bson.A)) != 4 {
		t.Errorf("第二批期望 4 条: %+v", c2)
	}
	if respValue(c2, "id").(int64) != id {
		t.Error("仍有剩余，期望游标 id 不变")
	}

	// 第三批：剩余 2 条，游标耗尽 id=0。
	r3 := s.DispatchCommand(bson.D{
		{Key: "getMore", Value: id},
		{Key: "collection", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "batchSize", Value: 4},
	})
	c3 := respValue(r3, "cursor").(bson.D)
	if len(respValue(c3, "nextBatch").(bson.A)) != 2 {
		t.Errorf("第三批期望剩余 2 条: %+v", c3)
	}
	if respValue(c3, "id").(int64) != 0 {
		t.Error("游标耗尽，期望 id=0")
	}

	// 游标应已被回收。
	if s.cursors.count() != 0 {
		t.Errorf("耗尽后应无活跃游标, 实际 %d", s.cursors.count())
	}
}

// TestGetMoreNotFound 验证对不存在游标的 getMore 返回错误。
func TestGetMoreNotFound(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "getMore", Value: int64(99999)},
		{Key: "collection", Value: "c"},
		{Key: "$db", Value: "test"},
	})
	if respValue(r, "ok") != 0.0 {
		t.Errorf("期望不存在游标返回 ok=0: %+v", r)
	}
	if respValue(r, "code") != int32(errs.CodeCursorNotFound) {
		t.Errorf("期望 CursorNotFound 错误码: %+v", r)
	}
}

// TestKillCursors 验证 killCursors 删除活跃游标并区分未找到。
func TestKillCursors(t *testing.T) {
	s := newTestServer(t)
	insertN(t, s, "test", "c", 10)

	cursor := findCursor(t, s, bson.D{
		{Key: "find", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "batchSize", Value: 4},
	})
	id := respValue(cursor, "id").(int64)

	r := s.DispatchCommand(bson.D{
		{Key: "killCursors", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "cursors", Value: bson.A{id, int64(88888)}},
	})
	killed := respValue(r, "cursorsKilled").(bson.A)
	notFound := respValue(r, "cursorsNotFound").(bson.A)
	if len(killed) != 1 || killed[0].(int64) != id {
		t.Errorf("期望 killed 含真实游标: %+v", r)
	}
	if len(notFound) != 1 {
		t.Errorf("期望 notFound 含无效游标: %+v", r)
	}
	// 被杀后 getMore 应报错。
	r2 := s.DispatchCommand(bson.D{
		{Key: "getMore", Value: id},
		{Key: "collection", Value: "c"},
		{Key: "$db", Value: "test"},
	})
	if respValue(r2, "ok") != 0.0 {
		t.Error("被杀游标的 getMore 应报错")
	}
}

// TestKillCursorsBadArg 验证 cursors 非数组时报错。
func TestKillCursorsBadArg(t *testing.T) {
	s := newTestServer(t)
	r := s.DispatchCommand(bson.D{
		{Key: "killCursors", Value: "c"},
		{Key: "$db", Value: "test"},
		{Key: "cursors", Value: 1},
	})
	if respValue(r, "ok") != 0.0 {
		t.Error("cursors 非数组应报错")
	}
}

// TestCursorReapExpired 验证空闲过期游标被回收。
func TestCursorReapExpired(t *testing.T) {
	m := newCursorManager()
	id := m.register("test.c", []bson.M{{"i": 1}, {"i": 2}})
	if m.count() != 1 {
		t.Fatalf("期望 1 个游标")
	}
	// 模拟游标已空闲超过 TTL。
	m.mu.Lock()
	m.cursors[id].lastaccess = time.Now().Add(-2 * cursorIdleTTL)
	m.mu.Unlock()

	if reaped := m.reapExpired(time.Now()); reaped != 1 {
		t.Errorf("期望回收 1 个过期游标, 实际 %d", reaped)
	}
	if m.count() != 0 {
		t.Errorf("回收后应无游标, 实际 %d", m.count())
	}
}

// TestInt64FromCommand 覆盖 int64FromCommand 的各类型分支。
func TestInt64FromCommand(t *testing.T) {
	cases := []struct {
		val  any
		want int64
	}{
		{int(1), 1},
		{int32(2), 2},
		{int64(3), 3},
		{float64(4.9), 4},
		{"x", 0},
	}
	for _, c := range cases {
		if got := int64FromCommand(c.val); got != c.want {
			t.Errorf("int64FromCommand(%v)=%d, 期望 %d", c.val, got, c.want)
		}
	}
}
