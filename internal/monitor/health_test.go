// Package monitor 的结构化 /health 端点测试。
package monitor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gomongo/godb/internal/metrics"
)

// stubProvider 是可编程的健康探针，用于测试 /health 聚合逻辑。
type stubProvider struct {
	name    string
	healthy bool
	detail  map[string]any
}

func (s stubProvider) HealthName() string                  { return s.name }
func (s stubProvider) HealthCheck() (bool, map[string]any) { return s.healthy, s.detail }

// doHealthRequest 向 /health 发起请求并解析响应。
func doHealthRequest(t *testing.T, h *Handler) (int, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatalf("请求 /health 失败: %v", err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	return resp.StatusCode, body
}

// TestHealthAllHealthy 验证所有组件健康时返回 200 + status ok。
func TestHealthAllHealthy(t *testing.T) {
	h := NewHandler(metrics.New())
	h.RegisterProvider(stubProvider{name: "storage", healthy: true})
	h.RegisterProvider(stubProvider{name: "engine", healthy: true, detail: map[string]any{"role": "primary"}})

	code, body := doHealthRequest(t, h)
	if code != http.StatusOK {
		t.Fatalf("全部健康应返回 200，实际 %d", code)
	}
	if body["status"] != "ok" {
		t.Fatalf("整体状态应为 ok，实际 %v", body["status"])
	}
	comps, ok := body["components"].(map[string]any)
	if !ok || len(comps) != 2 {
		t.Fatalf("应含 2 个组件，实际 %v", body["components"])
	}
}

// TestHealthDegraded 验证任一组件降级时整体返回 503 + degraded。
func TestHealthDegraded(t *testing.T) {
	h := NewHandler(metrics.New())
	h.RegisterProvider(stubProvider{name: "storage", healthy: true})
	h.RegisterProvider(stubProvider{
		name:    "replication",
		healthy: false,
		detail:  map[string]any{"lag_ms": float64(12000)},
	})

	code, body := doHealthRequest(t, h)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("组件降级应返回 503，实际 %d", code)
	}
	if body["status"] != "degraded" {
		t.Fatalf("整体状态应为 degraded，实际 %v", body["status"])
	}
	comps := body["components"].(map[string]any)
	repl := comps["replication"].(map[string]any)
	if repl["status"] != "degraded" {
		t.Fatalf("replication 应为 degraded，实际 %v", repl["status"])
	}
}

// TestHealthNoProviders 验证无组件时（仅就绪标志）返回 200。
func TestHealthNoProviders(t *testing.T) {
	h := NewHandler(metrics.New())
	code, body := doHealthRequest(t, h)
	if code != http.StatusOK {
		t.Fatalf("无组件且就绪应返回 200，实际 %d", code)
	}
	if body["status"] != "ok" {
		t.Fatalf("整体状态应为 ok，实际 %v", body["status"])
	}
}

// TestHealthNotReady 验证 SetReady(false) 时即使无组件也返回 503。
func TestHealthNotReady(t *testing.T) {
	h := NewHandler(metrics.New())
	h.SetReady(false)
	code, body := doHealthRequest(t, h)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("未就绪应返回 503，实际 %d", code)
	}
	if body["status"] != "degraded" {
		t.Fatalf("未就绪整体状态应为 degraded，实际 %v", body["status"])
	}
}
