// Package trace 的 span 树导出工具：把 span 树展平为可读/可记录的结构。
package trace

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// SpanReport 是 span 树中单个节点的展平视图，便于日志/JSON 导出。
type SpanReport struct {
	Name     string         `json:"name"`    // span 名称
	SpanID   uint64         `json:"span_id"` // span ID
	ParentID uint64         `json:"parent"`  // 父 span ID（0=根）
	Depth    int            `json:"depth"`   // 在树中的层级（根=0）
	Millis   float64        `json:"millis"`  // 耗时（毫秒）
	Attrs    map[string]any `json:"attrs"`   // 属性
}

// Flatten 以先序遍历把 span 树展平为报告切片（父在前、子在后）。
// 同一父下的子 span 按开始时间升序排列，保证输出顺序稳定可读。
func Flatten(root *Span) []SpanReport {
	if root == nil {
		return nil
	}
	var out []SpanReport
	var walk func(s *Span, depth int)
	walk = func(s *Span, depth int) {
		out = append(out, SpanReport{
			Name:     s.Name(),
			SpanID:   s.SpanID(),
			ParentID: s.ParentID(),
			Depth:    depth,
			Millis:   float64(s.Duration()) / float64(time.Millisecond),
			Attrs:    s.Attrs(),
		})
		children := s.Children()
		sort.SliceStable(children, func(i, j int) bool {
			return children[i].start.Before(children[j].start)
		})
		for _, c := range children {
			walk(c, depth+1)
		}
	}
	walk(root, 0)
	return out
}

// Format 把 span 树渲染为缩进的多行文本，便于人读（如 debug 日志）。
//
//	dispatch  1.20ms {command=find}
//	  engine.find  0.90ms {ns=db.coll}
//	    storage.scan  0.70ms
func Format(root *Span) string {
	reports := Flatten(root)
	var b strings.Builder
	for _, r := range reports {
		indent := strings.Repeat("  ", r.Depth)
		b.WriteString(fmt.Sprintf("%s%s  %.2fms", indent, r.Name, r.Millis))
		if len(r.Attrs) > 0 {
			// 属性按 key 排序，输出稳定。
			keys := make([]string, 0, len(r.Attrs))
			for k := range r.Attrs {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("%s=%v", k, r.Attrs[k]))
			}
			b.WriteString(" {" + strings.Join(parts, ", ") + "}")
		}
		b.WriteString("\n")
	}
	return b.String()
}
