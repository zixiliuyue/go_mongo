package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDefault 验证默认配置合理。
func TestDefault(t *testing.T) {
	cfg := Default()
	if cfg.Server.Port != 27017 {
		t.Errorf("默认端口应为 27017, 实际 %d", cfg.Server.Port)
	}
	if cfg.Storage.DataDir == "" {
		t.Error("默认数据目录不应为空")
	}
}

// TestLoadFromFile 验证从 YAML 文件加载配置。
func TestLoadFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
server:
  host: 0.0.0.0
  port: 12345
  max_connections: 500
storage:
  data_dir: /tmp/godb
  max_datafile_mb: 64
  sync_on_write: true
log:
  level: debug
  format: json
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	if cfg.Server.Port != 12345 || cfg.Server.Host != "0.0.0.0" {
		t.Errorf("服务器配置解析错误: %+v", cfg.Server)
	}
	if !cfg.Storage.SyncOnWrite || cfg.Log.Level != "debug" {
		t.Errorf("配置解析错误: %+v", cfg)
	}
}

// TestEnvOverride 验证环境变量覆盖配置。
func TestEnvOverride(t *testing.T) {
	t.Setenv("GODB_SERVER_PORT", "9999")
	t.Setenv("GODB_SERVER_HOST", "1.2.3.4")
	t.Setenv("GODB_SERVER_TLS_ENABLE", "true")
	t.Setenv("GODB_SERVER_TLS_CERT_FILE", "/tmp/cert.pem")
	t.Setenv("GODB_SERVER_TLS_KEY_FILE", "/tmp/key.pem")
	t.Setenv("GODB_STORAGE_DATA_DIR", "/data/x")
	t.Setenv("GODB_STORAGE_SYNC_ON_WRITE", "true")
	t.Setenv("GODB_LOG_LEVEL", "warn")
	t.Setenv("GODB_LOG_FORMAT", "json")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	if cfg.Server.Port != 9999 || cfg.Server.Host != "1.2.3.4" {
		t.Errorf("环境变量未覆盖服务器配置: %+v", cfg.Server)
	}
	if !cfg.Server.TLSEnable || cfg.Server.TLSCertFile != "/tmp/cert.pem" {
		t.Errorf("环境变量未覆盖 TLS 配置: %+v", cfg.Server)
	}
	if cfg.Storage.DataDir != "/data/x" || !cfg.Storage.SyncOnWrite {
		t.Errorf("环境变量未覆盖存储配置: %+v", cfg.Storage)
	}
}

// TestLoadMissingFile 验证不存在的配置文件报错。
func TestLoadMissingFile(t *testing.T) {
	if _, err := Load("/no/such/file.yaml"); err == nil {
		t.Error("期望不存在的文件报错")
	}
}

// TestValidateInvalid 验证非法配置被拒绝。
func TestValidateInvalid(t *testing.T) {
	t.Setenv("GODB_SERVER_PORT", "99999") // 超出端口范围
	if _, err := Load(""); err == nil {
		t.Error("期望非法端口报错")
	}
}

// TestLoadInvalidYAML 验证非法 YAML 报错。
func TestLoadInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	os.WriteFile(path, []byte("server: [invalid"), 0o644)
	if _, err := Load(path); err == nil {
		t.Error("期望非法 YAML 报错")
	}
}

// TestTLSValidation 验证 TLS 配置校验：启用 TLS 时要求 cert 和 key 均非空。
func TestTLSValidation(t *testing.T) {
	cfg := Default()
	cfg.Server.TLSEnable = true
	// 缺少 cert 和 key 应报错。
	if err := cfg.validate(); err == nil {
		t.Error("期望启用 TLS 却缺少证书时报错")
	}
	cfg.Server.TLSCertFile = "/tmp/cert.pem"
	cfg.Server.TLSKeyFile = "/tmp/key.pem"
	if err := cfg.validate(); err != nil {
		t.Errorf("证书文件已设置时不应报错: %v", err)
	}
}
