// Command server 是 godb 数据库的可执行入口。
//
// 它负责：加载配置、初始化日志、打开存储引擎、启动线路协议服务器，
// 并处理优雅关闭（收到 SIGINT/SIGTERM 时刷盘并等待在途请求完成）。
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gomongo/godb/internal/config"
	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/monitor"
	"github.com/gomongo/godb/internal/server"
	"github.com/gomongo/godb/internal/storage"
)

func main() {
	// 命令行参数：仅暴露配置文件路径，其余通过配置文件/环境变量控制。
	configPath := flag.String("config", "", "配置文件路径（YAML）")
	flag.Parse()

	if err := run(*configPath); err != nil {
		fmt.Fprintf(os.Stderr, "启动失败: %v\n", err)
		os.Exit(1)
	}
}

// run 承载主流程，返回错误而非直接退出，便于测试与错误处理。
func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}

	log := logger.New(cfg.Log.Level, cfg.Log.Format)
	log.Info("godb 正在启动",
		"port", cfg.Server.Port,
		"data_dir", cfg.Storage.DataDir,
	)

	// 打开磁盘存储引擎。
	store, err := storage.Open(storage.Options{
		Dir:         cfg.Storage.DataDir,
		MaxFileSize: int64(cfg.Storage.MaxDatafileMB) << 20,
		SyncOnWrite: cfg.Storage.SyncOnWrite,
		EnableWAL:   cfg.Storage.EnableWAL,
	})
	if err != nil {
		return err
	}
	defer store.Close()

	m := metrics.New()
	eng := engine.New(store, m)

	// 若配置了 oplog 持久化，则将 oplog 事件落盘（支持变更流/复制断点续读与崩溃恢复）。
	if cfg.Storage.PersistOplog {
		if err := eng.EnableOplogPersistent(cfg.Storage.DataDir, 0); err != nil {
			return fmt.Errorf("启用持久化 oplog 失败: %w", err)
		}
		log.Info("已启用持久化 oplog", "dir", cfg.Storage.DataDir)
		defer func() { _ = eng.CloseOplog() }()
	}

	// 若配置了 TLS，加载证书并创建 TLS 配置。
	var tlsConfig *tls.Config
	if cfg.Server.TLSEnable {
		cert, err := tls.LoadX509KeyPair(cfg.Server.TLSCertFile, cfg.Server.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("加载 TLS 证书失败: %w", err)
		}
		tlsConfig = &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12, // 强制最低 TLS 1.2，禁用不安全的旧协议
		}
		log.Info("TLS 证书已加载", "cert_file", cfg.Server.TLSCertFile)
	}

	srv := server.New(server.Options{
		Engine:         eng,
		Logger:         log,
		MaxConnections: cfg.Server.MaxConnections,
		TLSConfig:      tlsConfig,
		AuthEnabled:    cfg.Server.AuthEnable,
	})

	// 后台周期性输出性能指标，满足"性能监控 + 日志记录"要求。
	stopMetrics := startMetricsReporter(log, m)
	defer close(stopMetrics)

	// 后台周期性回收 TTL 过期文档。
	stopTTL := startTTLReaper(log, eng)
	defer close(stopTTL)

	// 启动 HTTP 监控端点（健康检查 + Prometheus 指标），便于容器化部署和运维监控。
	var monitorSrv *http.Server
	if cfg.Server.MonitorAddr != "" {
		monitorSrv = monitor.StartServer(cfg.Server.MonitorAddr, m)
		log.Info("HTTP 监控端点已启动", "addr", cfg.Server.MonitorAddr)
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = monitorSrv.Shutdown(ctx)
		}()
	}

	// 在独立 goroutine 中启动服务，主 goroutine 等待退出信号。
	errCh := make(chan error, 1)
	go func() {
		addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
		errCh <- srv.Serve(addr)
	}()

	// 监听系统信号，实现优雅关闭。
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case sig := <-sigCh:
		log.Info("收到退出信号，正在优雅关闭", "signal", sig.String())
		srv.Close()
		return nil
	}
}

// startTTLReaper 启动一个后台协程，每 60 秒回收一次 TTL 过期文档。
// 返回的 channel 被关闭时，协程退出。
func startTTLReaper(log *logger.Logger, eng *engine.Engine) chan struct{} {
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				n, err := eng.ReapExpired(time.Now())
				if err != nil {
					log.Warn("TTL 回收出错", "err", err)
					continue
				}
				if n > 0 {
					log.Info("TTL 回收过期文档", "deleted", n)
				}
			}
		}
	}()
	return stop
}

// startMetricsReporter 启动一个后台协程，每 30 秒输出一次指标快照。
// 返回的 channel 被关闭时，协程退出。
func startMetricsReporter(log *logger.Logger, m *metrics.Metrics) chan struct{} {
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				snap := m.Snapshot()
				log.Info("性能指标快照",
					"insert", snap.InsertCount,
					"find", snap.FindCount,
					"update", snap.UpdateCount,
					"delete", snap.DeleteCount,
					"errors", snap.ErrorCount,
					"avg_latency", snap.AvgLatency.String(),
					"p50", snap.P50Latency.String(),
					"p90", snap.P90Latency.String(),
					"p99", snap.P99Latency.String(),
					"total_ops", snap.TotalOps,
				)
			}
		}
	}()
	return stop
}
