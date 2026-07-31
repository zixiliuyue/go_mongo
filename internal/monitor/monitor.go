// Package monitor 提供 HTTP 健康检查与 Prometheus 兼容的指标监控端点。
//
// 该包不引入任何第三方依赖，仅使用 Go 标准库 net/http 实现，
// 满足容器化部署（Kubernetes 探针）和运维监控的基本需求。
//
// 端点说明：
//   - GET /healthz：健康检查，返回 200 + JSON 状态（含正常运行时间）
//   - GET /metrics：Prometheus 文本格式指标，包含 CRUD 计数、错误数、延迟分位数
package monitor

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gomongo/godb/internal/metrics"
)

// Handler 是 HTTP 监控端点的处理器，持有指标数据的引用。
type Handler struct {
	metrics   *metrics.Metrics
	startAt   time.Time // 服务启动时间，用于计算 uptime
	ready     atomic.Bool
	providers []HealthProvider // 各子系统健康探针（可选）
}

// HealthProvider 抽象一个子系统的健康检查。各子系统（存储/复制/缓存等）实现它，
// 由 /health 端点聚合，返回结构化的分组件健康视图，便于运维定位"哪个组件降级"。
type HealthProvider interface {
	// HealthName 返回组件名称（如 "storage"、"replication"）。
	HealthName() string
	// HealthCheck 返回该组件的健康状态：healthy 表示是否正常，detail 为可选细节
	//（如 {"role":"leader","lag_ms":12}），供运维排查使用。
	HealthCheck() (healthy bool, detail map[string]any)
}

// componentHealth 是单个组件在响应中的健康视图。
type componentHealth struct {
	Status string         `json:"status"`           // "ok" 或 "degraded"
	Detail map[string]any `json:"detail,omitempty"` // 组件自定义细节
}

// NewHandler 创建一个新的监控端点处理器。
//
// 参数说明：
//   - m: 指标收集器实例，用于在 /metrics 端点暴露运行时数据
//
// 返回值：
//   - *Handler: 已初始化的处理器，可直接注册到 http.ServeMux
func NewHandler(m *metrics.Metrics) *Handler {
	h := &Handler{
		metrics: m,
		startAt: time.Now(),
	}
	h.ready.Store(true) // 默认就绪
	return h
}

// SetReady 设置服务的就绪状态，用于控制 /healthz 的响应。
// ready=false 时 /healthz 返回 503，适合 Kubernetes readiness probe 场景。
func (h *Handler) SetReady(ready bool) {
	h.ready.Store(ready)
}

// RegisterProvider 注册一个子系统健康探针，供 /health 端点聚合。
func (h *Handler) RegisterProvider(p HealthProvider) {
	h.providers = append(h.providers, p)
}

// RegisterRoutes 将所有监控路由注册到指定的 http.ServeMux。
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/healthz", h.handleHealthz)
	mux.HandleFunc("/health", h.handleHealth)
	mux.HandleFunc("/metrics", h.handleMetrics)
}

// handleHealth 处理 /health 结构化健康检查请求。
//
// 相比 /healthz 的简单存活探针，本端点聚合各子系统（存储/复制/缓存等）的健康状态，
// 返回结构化 JSON，便于运维定位"整体健康但某组件降级"的情形：
//
//	{
//	  "status": "ok",              // 任一组件 degraded 则整体为 "degraded"
//	  "uptime": "1h2m3s",
//	  "components": {
//	    "storage": {"status": "ok"},
//	    "replication": {"status": "degraded", "detail": {"lag_ms": 12000}}
//	  }
//	}
//
// 任一组件不健康时整体 HTTP 状态返回 503，便于编排系统据此路由/告警。
func (h *Handler) handleHealth(w http.ResponseWriter, _ *http.Request) {
	components := make(map[string]componentHealth, len(h.providers))
	overallHealthy := h.ready.Load()

	for _, p := range h.providers {
		healthy, detail := p.HealthCheck()
		status := "ok"
		if !healthy {
			status = "degraded"
			overallHealthy = false
		}
		components[p.HealthName()] = componentHealth{Status: status, Detail: detail}
	}

	resp := map[string]any{
		"status":     "ok",
		"uptime":     time.Since(h.startAt).Truncate(time.Second).String(),
		"components": components,
	}
	w.Header().Set("Content-Type", "application/json")
	if overallHealthy {
		w.WriteHeader(http.StatusOK)
	} else {
		resp["status"] = "degraded"
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// handleHealthz 处理 /healthz 健康检查请求。
//
// 响应格式：
//   - 就绪（ready=true）：HTTP 200 + {"status":"ok","uptime":"1h2m3s"}
//   - 未就绪（ready=false）：HTTP 503 + {"status":"not_ready","uptime":"1h2m3s"}
//
// uptime 字段值为服务自启动到当前时刻的耗时，便于监控系统判断实例是否重启。
func (h *Handler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	uptime := time.Since(h.startAt).Truncate(time.Second).String()
	w.Header().Set("Content-Type", "application/json")

	if h.ready.Load() {
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "ok",
			"uptime": uptime,
		})
	} else {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "not_ready",
			"uptime": uptime,
		})
	}
}

// handleMetrics 处理 /metrics 请求，返回 Prometheus 兼容的文本格式指标。
//
// 暴露的指标包括：
//   - godb_insert_total: 累计插入操作数（counter）
//   - godb_find_total:   累计查询操作数（counter）
//   - godb_update_total: 累计更新操作数（counter）
//   - godb_delete_total: 累计删除操作数（counter）
//   - godb_error_total:  累计错误数（counter）
//   - godb_ops_total:    总操作数（counter）
//   - godb_latency_avg_seconds: 平均延迟（gauge）
//   - godb_latency_p50_seconds: P50 延迟（gauge）
//   - godb_latency_p90_seconds: P90 延迟（gauge）
//   - godb_latency_p99_seconds: P99 延迟（gauge）
//
// 输出格式符合 Prometheus exposition format 规范。
func (h *Handler) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	snap := h.metrics.Snapshot()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")

	// 格式化输出 Prometheus 指标文本。
	fmt.Fprintf(w, "# HELP godb_insert_total Total number of insert operations.\n")
	fmt.Fprintf(w, "# TYPE godb_insert_total counter\n")
	fmt.Fprintf(w, "godb_insert_total %d\n", snap.InsertCount)

	fmt.Fprintf(w, "# HELP godb_find_total Total number of find operations.\n")
	fmt.Fprintf(w, "# TYPE godb_find_total counter\n")
	fmt.Fprintf(w, "godb_find_total %d\n", snap.FindCount)

	fmt.Fprintf(w, "# HELP godb_update_total Total number of update operations.\n")
	fmt.Fprintf(w, "# TYPE godb_update_total counter\n")
	fmt.Fprintf(w, "godb_update_total %d\n", snap.UpdateCount)

	fmt.Fprintf(w, "# HELP godb_delete_total Total number of delete operations.\n")
	fmt.Fprintf(w, "# TYPE godb_delete_total counter\n")
	fmt.Fprintf(w, "godb_delete_total %d\n", snap.DeleteCount)

	fmt.Fprintf(w, "# HELP godb_error_total Total number of errors.\n")
	fmt.Fprintf(w, "# TYPE godb_error_total counter\n")
	fmt.Fprintf(w, "godb_error_total %d\n", snap.ErrorCount)

	fmt.Fprintf(w, "# HELP godb_ops_total Total number of operations.\n")
	fmt.Fprintf(w, "# TYPE godb_ops_total counter\n")
	fmt.Fprintf(w, "godb_ops_total %d\n", snap.TotalOps)

	fmt.Fprintf(w, "# HELP godb_latency_avg_seconds Average operation latency in seconds.\n")
	fmt.Fprintf(w, "# TYPE godb_latency_avg_seconds gauge\n")
	fmt.Fprintf(w, "godb_latency_avg_seconds %f\n", snap.AvgLatency.Seconds())

	fmt.Fprintf(w, "# HELP godb_latency_p50_seconds P50 operation latency in seconds.\n")
	fmt.Fprintf(w, "# TYPE godb_latency_p50_seconds gauge\n")
	fmt.Fprintf(w, "godb_latency_p50_seconds %f\n", snap.P50Latency.Seconds())

	fmt.Fprintf(w, "# HELP godb_latency_p90_seconds P90 operation latency in seconds.\n")
	fmt.Fprintf(w, "# TYPE godb_latency_p90_seconds gauge\n")
	fmt.Fprintf(w, "godb_latency_p90_seconds %f\n", snap.P90Latency.Seconds())

	fmt.Fprintf(w, "# HELP godb_latency_p99_seconds P99 operation latency in seconds.\n")
	fmt.Fprintf(w, "# TYPE godb_latency_p99_seconds gauge\n")
	fmt.Fprintf(w, "godb_latency_p99_seconds %f\n", snap.P99Latency.Seconds())
}

// StartServer 启动 HTTP 监控服务器，在独立 goroutine 中运行。
//
// 参数说明：
//   - addr: 监听地址，形如 ":8080" 或 "127.0.0.1:8080"
//   - m: 指标收集器，用于暴露运行时指标
//
// 返回值：
//   - *http.Server: 已启动的 HTTP 服务器实例，调用方可通过 Shutdown() 优雅关闭
//
// 用法示例：
//
//	srv := monitor.StartServer(":8080", metrics.New())
//	defer srv.Shutdown(context.Background())
func StartServer(addr string, m *metrics.Metrics, providers ...HealthProvider) *http.Server {
	handler := NewHandler(m)
	for _, p := range providers {
		handler.RegisterProvider(p)
	}
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	srv := &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
		IdleTimeout:  30 * time.Second,
	}

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			// 非预期关闭错误，静默处理（生产环境应使用日志库）。
			_ = err
		}
	}()
	return srv
}
