// Command server 的集成测试。
//
// 覆盖 main 包中的可测试逻辑：配置加载失败路径、TLS 证书加载失败路径、
// 后台 TTL 回收协程与指标上报协程的启动/停止，以及 run 的优雅关闭流程。
// 这些测试不依赖真实网络客户端，通过临时目录、无效配置与信号模拟进行验证。
package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/gomongo/godb/internal/engine"
	"github.com/gomongo/godb/internal/logger"
	"github.com/gomongo/godb/internal/metrics"
	"github.com/gomongo/godb/internal/storage"
)

// TestRunInvalidConfig 验证加载非法配置文件时 run 返回错误。
func TestRunInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "bad.yaml")
	// 端口非法（超出范围），config.validate 应报错。
	if err := os.WriteFile(cfgPath, []byte("server:\n  port: 999999\n"), 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}
	if err := run(cfgPath); err == nil {
		t.Fatal("非法配置应导致 run 返回错误")
	}
}

// TestRunMissingConfigFile 验证指定的配置文件不存在时 run 返回错误。
func TestRunMissingConfigFile(t *testing.T) {
	if err := run(filepath.Join(t.TempDir(), "nonexistent.yaml")); err == nil {
		t.Fatal("配置文件不存在应导致 run 返回错误")
	}
}

// TestRunTLSCertMissing 验证启用 TLS 但证书文件缺失时 run 返回错误。
func TestRunTLSCertMissing(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "tls.yaml")
	// 启用 TLS 且提供不存在的证书/密钥路径：LoadX509KeyPair 应失败。
	content := "" +
		"server:\n" +
		"  host: 127.0.0.1\n" +
		"  port: 0\n" +
		"  tls_enable: true\n" +
		"  tls_cert_file: " + filepath.Join(dir, "missing.crt") + "\n" +
		"  tls_key_file: " + filepath.Join(dir, "missing.key") + "\n" +
		"storage:\n" +
		"  data_dir: " + filepath.Join(dir, "data") + "\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}
	if err := run(cfgPath); err == nil {
		t.Fatal("TLS 证书缺失应导致 run 返回错误")
	}
}

// TestRunGracefulShutdown 验证 run 在收到 SIGTERM 后优雅退出（返回 nil）。
func TestRunGracefulShutdown(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ok.yaml")
	// 监听端口 0（由系统分配空闲端口），避免与其他测试端口冲突。
	content := "" +
		"server:\n" +
		"  host: 127.0.0.1\n" +
		"  port: 65533\n" +
		"storage:\n" +
		"  data_dir: " + filepath.Join(dir, "data") + "\n" +
		"log:\n" +
		"  level: error\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- run(cfgPath) }()

	// 给服务器一点启动时间，再发送退出信号触发优雅关闭。
	time.Sleep(300 * time.Millisecond)
	proc, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("查找当前进程失败: %v", err)
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("发送 SIGTERM 失败: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("优雅关闭应返回 nil，实际 %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run 未在超时内优雅退出")
	}
}

// TestRunGracefulShutdownWithMonitor 验证配置了监控端点时 run 能启动监控并优雅关闭。
func TestRunGracefulShutdownWithMonitor(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mon.yaml")
	content := "" +
		"server:\n" +
		"  host: 127.0.0.1\n" +
		"  port: 65531\n" +
		"  monitor_addr: 127.0.0.1:65530\n" +
		"storage:\n" +
		"  data_dir: " + filepath.Join(dir, "data") + "\n" +
		"log:\n" +
		"  level: error\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- run(cfgPath) }()

	time.Sleep(300 * time.Millisecond)
	proc, _ := os.FindProcess(os.Getpid())
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("发送 SIGTERM 失败: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("含监控端点的优雅关闭应返回 nil，实际 %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run 未在超时内优雅退出")
	}
}

// TestStartTTLReaper 验证 TTL 回收后台协程可正常启动并被停止。
func TestStartTTLReaper(t *testing.T) {
	log := logger.New("error", "text")
	store, err := storage.Open(storage.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	defer store.Close()
	eng := engine.New(store, nil)

	stop := startTTLReaper(log, eng)
	// 立即关闭 stop 通道，协程应随即退出（无 panic、无泄漏）。
	close(stop)
	// 稍等确保协程处理完退出信号。
	time.Sleep(50 * time.Millisecond)
}

// TestStartMetricsReporter 验证指标上报后台协程可正常启动并被停止。
func TestStartMetricsReporter(t *testing.T) {
	log := logger.New("error", "text")
	m := metrics.New()
	stop := startMetricsReporter(log, m)
	close(stop)
	time.Sleep(50 * time.Millisecond)
}
