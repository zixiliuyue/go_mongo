// Package monitor 的 HTTP 监控端点单元测试。
//
// 本文件覆盖 /healthz 和 /metrics 两个端点的测试用例，包括：
//   - 正常业务流程：健康检查返回 200、指标返回 Prometheus 格式
//   - 边界条件处理：就绪状态切换、空指标数据、无请求体
//   - 异常情况错误处理：未就绪返回 503
//
// 所有测试使用 httptest.NewServer 启动临时 HTTP 服务器，无需手动绑定端口。
package monitor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gomongo/godb/internal/metrics"
)

// newTestMetrics 创建一个预填充了已知数据的指标收集器，用于可预测的测试结果。
//
// 返回值：
//   - *metrics.Metrics: 包含 2 次 Insert + 1 次 Find + 1 次 Error 的指标实例
//
// 设计说明：使用已知数据可以在测试中精确断言指标值，避免随机性。
func newTestMetrics() *metrics.Metrics {
	m := metrics.New()
	m.IncOp(metrics.OpInsert)
	m.IncOp(metrics.OpInsert)
	m.IncOp(metrics.OpFind)
	m.IncOp(metrics.OpUpdate)
	m.IncOp(metrics.OpDelete)
	m.IncError()
	m.Observe(10 * time.Millisecond)
	m.Observe(20 * time.Millisecond)
	return m
}

// ---- /healthz 端点测试 ----

// TestHealthzOK 验证 /healthz 在就绪状态下返回 200 OK。
//
// 测试逻辑：
//   - 创建默认就绪的 Handler
//   - 发送 GET /healthz 请求
//   - 验证状态码为 200，响应体包含 "status":"ok" 和 uptime 字段
//
// 预期结果：HTTP 200，JSON 响应中包含 status=ok 和 uptime 字段。
func TestHealthzOK(t *testing.T) {
	h := NewHandler(metrics.New())
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	h.handleHealthz(rec, req)

	// 验证状态码为 200。
	if rec.Code != http.StatusOK {
		t.Fatalf("期望状态码 200, 实际 %d", rec.Code)
	}
	// 验证 JSON 响应体包含 status=ok。
	body := rec.Body.String()
	if !strings.Contains(body, `"status":"ok"`) {
		t.Errorf("期望响应包含 status=ok, 实际: %s", body)
	}
	if !strings.Contains(body, `"uptime"`) {
		t.Errorf("期望响应包含 uptime 字段, 实际: %s", body)
	}
}

// TestHealthzNotReady 验证 /healthz 在未就绪状态下返回 503。
//
// 测试逻辑：
//   - 创建 Handler 并调用 SetReady(false)
//   - 发送 GET /healthz 请求
//   - 验证状态码为 503，响应体包含 "status":"not_ready"
//
// 预期结果：HTTP 503，JSON 响应中包含 status=not_ready。
func TestHealthzNotReady(t *testing.T) {
	h := NewHandler(metrics.New())
	h.SetReady(false) // 标记为未就绪

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	h.handleHealthz(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("期望状态码 503, 实际 %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"status":"not_ready"`) {
		t.Errorf("期望响应包含 status=not_ready, 实际: %s", body)
	}
}

// TestHealthzContentType 验证 /healthz 返回正确的 Content-Type 头。
//
// 测试逻辑：
//   - 发送 GET /healthz 请求
//   - 验证 Content-Type 为 application/json
//
// 预期结果：Content-Type 头包含 application/json。
func TestHealthzContentType(t *testing.T) {
	h := NewHandler(metrics.New())
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	h.handleHealthz(rec, req)

	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("期望 Content-Type 为 application/json, 实际: %s", ct)
	}
}

// ---- /metrics 端点测试 ----

// TestMetricsFormat 验证 /metrics 返回 Prometheus 兼容的文本格式。
//
// 测试逻辑：
//   - 使用预填充的指标数据
//   - 发送 GET /metrics 请求
//   - 验证响应包含 Prometheus 格式的 HELP/TYPE 行和指标值
//
// 预期结果：响应包含 godb_insert_total、godb_find_total 等指标及其预期值。
func TestMetricsFormat(t *testing.T) {
	m := newTestMetrics()
	h := NewHandler(m)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()

	h.handleMetrics(rec, req)

	body := rec.Body.String()

	// 验证 Prometheus 格式：HELP + TYPE 注释行。
	if !strings.Contains(body, "# HELP godb_insert_total") {
		t.Error("期望包含 HELP 行")
	}
	if !strings.Contains(body, "# TYPE godb_insert_total counter") {
		t.Error("期望包含 TYPE 行")
	}
	// 验证指标值：insert=2, find=1, update=1, delete=1, error=1。
	if !strings.Contains(body, "godb_insert_total 2") {
		t.Errorf("期望 insert_total=2, 实际: %s", body)
	}
	if !strings.Contains(body, "godb_find_total 1") {
		t.Errorf("期望 find_total=1, 实际: %s", body)
	}
	if !strings.Contains(body, "godb_update_total 1") {
		t.Errorf("期望 update_total=1, 实际: %s", body)
	}
	if !strings.Contains(body, "godb_delete_total 1") {
		t.Errorf("期望 delete_total=1, 实际: %s", body)
	}
	if !strings.Contains(body, "godb_error_total 1") {
		t.Errorf("期望 error_total=1, 实际: %s", body)
	}
	if !strings.Contains(body, "godb_ops_total 2") {
		t.Errorf("期望 ops_total=2（2 次 Observe 调用）, 实际: %s", body)
	}
}

// TestMetricsContainsLatency 验证 /metrics 返回延迟分位数指标。
//
// 测试逻辑：
//   - 预填充数据包含 2 次 Observe（10ms 和 20ms）
//   - 验证 /metrics 响应包含 avg、p50、p90、p99 延迟指标
//
// 预期结果：响应中包含 godb_latency_avg_seconds、p50、p90、p99 字段。
func TestMetricsContainsLatency(t *testing.T) {
	m := newTestMetrics()
	h := NewHandler(m)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()

	h.handleMetrics(rec, req)

	body := rec.Body.String()
	// 验证延迟指标存在。
	for _, name := range []string{"avg", "p50", "p90", "p99"} {
		metric := "godb_latency_" + name + "_seconds"
		if !strings.Contains(body, metric) {
			t.Errorf("期望包含 %s 指标", metric)
		}
	}
}

// TestMetricsContentType 验证 /metrics 返回正确的 Content-Type。
//
// 测试逻辑：
//   - 发送 GET /metrics 请求
//   - 验证 Content-Type 为 text/plain
//
// 预期结果：Content-Type 为 text/plain，符合 Prometheus exposition format 规范。
func TestMetricsContentType(t *testing.T) {
	h := NewHandler(metrics.New())
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()

	h.handleMetrics(rec, req)

	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/plain") {
		t.Errorf("期望 Content-Type 为 text/plain, 实际: %s", ct)
	}
}

// ---- 边界条件测试 ----

// TestMetricsEmpty 验证空指标数据时 /metrics 不报错且返回零值。
//
// 测试逻辑：
//   - 使用全新的空指标收集器
//   - 发送 GET /metrics 请求
//   - 验证返回正确的指标名和零值
//
// 预期结果：所有指标值为 0，不报错。
func TestMetricsEmpty(t *testing.T) {
	h := NewHandler(metrics.New())
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()

	h.handleMetrics(rec, req)

	body := rec.Body.String()
	// 空指标数据应返回 0 值。
	if !strings.Contains(body, "godb_insert_total 0") {
		t.Errorf("空指标期望 insert_total=0, 实际: %s", body)
	}
	if !strings.Contains(body, "godb_error_total 0") {
		t.Errorf("空指标期望 error_total=0, 实际: %s", body)
	}
}

// TestMetricsMultipleCalls 验证多次调用 /metrics 返回一致的指标值。
//
// 测试逻辑：
//   - 使用预填充数据
//   - 连续两次调用 /metrics
//   - 验证两次返回的指标值一致
//
// 预期结果：两次调用的 insert_total 值相同（指标数据未变）。
func TestMetricsMultipleCalls(t *testing.T) {
	h := NewHandler(newTestMetrics())

	// 第一次调用。
	rec1 := httptest.NewRecorder()
	h.handleMetrics(rec1, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body1 := rec1.Body.String()

	// 第二次调用。
	rec2 := httptest.NewRecorder()
	h.handleMetrics(rec2, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body2 := rec2.Body.String()

	// 验证两次响应一致。
	if body1 != body2 {
		t.Error("多次调用 /metrics 应返回相同结果")
	}
}

// ---- 集成测试 ----

// TestMonitorHTTPIntegration 通过 httptest 服务器验证端点路由注册。
//
// 测试逻辑：
//   - 创建 Handler 并注册到 ServeMux
//   - 通过 httptest.NewServer 启动完整 HTTP 服务
//   - 分别请求 /healthz 和 /metrics 端点
//   - 验证两个端点都正确响应
//
// 预期结果：/healthz 返回 200，/metrics 返回 200 且包含指标数据。
func TestMonitorHTTPIntegration(t *testing.T) {
	m := newTestMetrics()
	h := NewHandler(m)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	// 启动测试 HTTP 服务器。
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 测试 /healthz 端点。
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("请求 /healthz 失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/healthz 期望 200, 实际 %d", resp.StatusCode)
	}

	// 测试 /metrics 端点。
	resp2, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("请求 /metrics 失败: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("/metrics 期望 200, 实际 %d", resp2.StatusCode)
	}
}

// TestSetReadyToggle 验证就绪状态切换的完整流程。
//
// 测试逻辑：
//   - 初始就绪：/healthz 返回 200
//   - 设为未就绪：/healthz 返回 503
//   - 恢复就绪：/healthz 返回 200
//
// 预期结果：状态切换正确反映在 /healthz 的 HTTP 状态码中。
func TestSetReadyToggle(t *testing.T) {
	h := NewHandler(metrics.New())

	// 初始状态：就绪。
	rec := httptest.NewRecorder()
	h.handleHealthz(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("初始状态期望 200, 实际 %d", rec.Code)
	}

	// 切换为未就绪。
	h.SetReady(false)
	rec = httptest.NewRecorder()
	h.handleHealthz(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未就绪期望 503, 实际 %d", rec.Code)
	}

	// 恢复为就绪。
	h.SetReady(true)
	rec = httptest.NewRecorder()
	h.handleHealthz(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("恢复就绪后期望 200, 实际 %d", rec.Code)
	}
}
