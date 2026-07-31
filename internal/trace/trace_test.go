// Package trace 的单元测试：覆盖 span 父子关系、context 传播、属性、耗时、
// 幂等 End、并发安全与导出（Flatten/Format）。
package trace

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRootSpan 验证根 span 的基本属性：无父、trace/span ID 非零。
func TestRootSpan(t *testing.T) {
	ctx, span := StartSpan(context.Background(), "root")
	defer span.End()

	if span.Name() != "root" {
		t.Fatalf("名称应为 root，实际 %s", span.Name())
	}
	if span.ParentID() != 0 {
		t.Fatalf("根 span 的 parentID 应为 0，实际 %d", span.ParentID())
	}
	if span.TraceID() == 0 || span.SpanID() == 0 {
		t.Fatal("traceID/spanID 应非零")
	}
	if SpanFromContext(ctx) != span {
		t.Fatal("ctx 中应能取回当前 span")
	}
}

// TestChildSpanInheritance 验证子 span 继承 traceID、parentID 指向父、挂到父的 children。
func TestChildSpanInheritance(t *testing.T) {
	ctx, parent := StartSpan(context.Background(), "parent")
	_, child := StartSpan(ctx, "child")

	if child.TraceID() != parent.TraceID() {
		t.Fatal("子 span 应继承父的 traceID")
	}
	if child.ParentID() != parent.SpanID() {
		t.Fatalf("子 span 的 parentID 应指向父，期望 %d，实际 %d", parent.SpanID(), child.ParentID())
	}
	kids := parent.Children()
	if len(kids) != 1 || kids[0] != child {
		t.Fatal("子 span 应挂到父的 children 列表")
	}
}

// TestNilContext 验证 StartSpan 对 nil context 的容错。
func TestNilContext(t *testing.T) {
	//nolint:staticcheck // 有意传入 nil 以测试容错
	_, span := StartSpan(nil, "x")
	if span == nil || span.ParentID() != 0 {
		t.Fatal("nil ctx 应产生一个根 span")
	}
}

// TestSpanFromContextAbsent 验证无 span 的 ctx 返回 nil。
func TestSpanFromContextAbsent(t *testing.T) {
	if SpanFromContext(context.Background()) != nil {
		t.Fatal("空 ctx 不应含 span")
	}
	if SpanFromContext(nil) != nil {
		t.Fatal("nil ctx 应返回 nil")
	}
}

// TestSetAttrAndSnapshot 验证属性设置与只读快照。
func TestSetAttrAndSnapshot(t *testing.T) {
	_, span := StartSpan(context.Background(), "s")
	span.SetAttr("command", "find")
	span.SetAttr("ns", "db.coll")

	attrs := span.Attrs()
	if attrs["command"] != "find" || attrs["ns"] != "db.coll" {
		t.Fatalf("属性不匹配: %v", attrs)
	}
	// 修改快照不应影响内部状态。
	attrs["command"] = "mutated"
	if span.Attrs()["command"] != "find" {
		t.Fatal("Attrs 应返回只读快照")
	}
}

// TestSetAttrAfterEnd 验证 span 结束后 SetAttr 无效果（不记录到已上报数据）。
func TestSetAttrAfterEnd(t *testing.T) {
	_, span := StartSpan(context.Background(), "s")
	span.End()
	span.SetAttr("late", true)
	if _, ok := span.Attrs()["late"]; ok {
		t.Fatal("结束后不应再记录属性")
	}
}

// TestEndIdempotentAndDuration 验证 End 幂等、Duration 正确。
func TestEndIdempotentAndDuration(t *testing.T) {
	_, span := StartSpan(context.Background(), "s")
	time.Sleep(2 * time.Millisecond)
	span.End()
	d1 := span.Duration()
	if d1 <= 0 {
		t.Fatal("耗时应为正")
	}
	span.End() // 幂等：不改变已记录的结束时间
	time.Sleep(2 * time.Millisecond)
	if span.Duration() != d1 {
		t.Fatal("重复 End 不应改变耗时")
	}
}

// TestDurationBeforeEnd 验证未结束时 Duration 返回至今耗时。
func TestDurationBeforeEnd(t *testing.T) {
	_, span := StartSpan(context.Background(), "s")
	time.Sleep(1 * time.Millisecond)
	if span.Duration() <= 0 {
		t.Fatal("未结束时也应返回正耗时")
	}
}

// TestNilSpanSafe 验证 nil span 的方法调用安全。
func TestNilSpanSafe(t *testing.T) {
	var s *Span
	s.SetAttr("k", 1) // 不 panic
	s.End()           // 不 panic
}

// TestFlattenTree 验证 span 树展平的顺序与层级。
func TestFlattenTree(t *testing.T) {
	ctx, root := StartSpan(context.Background(), "dispatch")
	ctx2, mid := StartSpan(ctx, "engine.find")
	_, leaf := StartSpan(ctx2, "storage.scan")
	leaf.End()
	mid.End()
	root.SetAttr("command", "find")
	root.End()

	reports := Flatten(root)
	if len(reports) != 3 {
		t.Fatalf("应有 3 个节点，实际 %d", len(reports))
	}
	if reports[0].Name != "dispatch" || reports[0].Depth != 0 {
		t.Fatalf("首节点应为 dispatch depth0，实际 %+v", reports[0])
	}
	if reports[1].Name != "engine.find" || reports[1].Depth != 1 {
		t.Fatalf("次节点应为 engine.find depth1，实际 %+v", reports[1])
	}
	if reports[2].Name != "storage.scan" || reports[2].Depth != 2 {
		t.Fatalf("末节点应为 storage.scan depth2，实际 %+v", reports[2])
	}
}

// TestFlattenNil 验证空输入。
func TestFlattenNil(t *testing.T) {
	if Flatten(nil) != nil {
		t.Fatal("nil root 应返回 nil")
	}
}

// TestFormat 验证文本渲染含缩进、名称、耗时与属性。
func TestFormat(t *testing.T) {
	ctx, root := StartSpan(context.Background(), "dispatch")
	_, child := StartSpan(ctx, "engine.find")
	child.SetAttr("ns", "db.coll")
	child.End()
	root.SetAttr("command", "find")
	root.End()

	out := Format(root)
	if !strings.Contains(out, "dispatch") || !strings.Contains(out, "command=find") {
		t.Fatalf("输出应含根 span 与属性:\n%s", out)
	}
	if !strings.Contains(out, "  engine.find") || !strings.Contains(out, "ns=db.coll") {
		t.Fatalf("输出应含缩进的子 span 与属性:\n%s", out)
	}
}

// TestConcurrentSpans 验证并发开启子 span 与设置属性的安全性（配合 -race）。
func TestConcurrentSpans(t *testing.T) {
	ctx, root := StartSpan(context.Background(), "root")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, sp := StartSpan(ctx, "child")
			sp.SetAttr("i", i)
			sp.End()
		}(i)
	}
	wg.Wait()
	root.End()
	if len(root.Children()) != 16 {
		t.Fatalf("应有 16 个子 span，实际 %d", len(root.Children()))
	}
}
