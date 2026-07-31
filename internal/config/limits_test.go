// Package config 的输入限制配置测试（安全加固）。
package config

import (
	"testing"
)

// TestDefaultLimits 验证默认配置包含合理的输入限制值。
func TestDefaultLimits(t *testing.T) {
	cfg := Default()
	if cfg.Server.MaxBatchSize != 1000 {
		t.Errorf("默认批量上限应为 1000，实际 %d", cfg.Server.MaxBatchSize)
	}
	if cfg.Storage.MaxDocumentSizeMB != 16 {
		t.Errorf("默认文档大小上限应为 16MB，实际 %d", cfg.Storage.MaxDocumentSizeMB)
	}
	if cfg.Storage.MaxBSONDepth != 20 {
		t.Errorf("默认 BSON 深度上限应为 20，实际 %d", cfg.Storage.MaxBSONDepth)
	}
}

// TestLimitsFromEnv 验证环境变量可覆盖输入限制。
func TestLimitsFromEnv(t *testing.T) {
	t.Setenv("GODB_SERVER_MAX_BATCH_SIZE", "500")
	t.Setenv("GODB_STORAGE_MAX_DOCUMENT_SIZE_MB", "8")
	t.Setenv("GODB_STORAGE_MAX_BSON_DEPTH", "10")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if cfg.Server.MaxBatchSize != 500 {
		t.Errorf("批量上限应被环境变量覆盖为 500，实际 %d", cfg.Server.MaxBatchSize)
	}
	if cfg.Storage.MaxDocumentSizeMB != 8 {
		t.Errorf("文档大小上限应被覆盖为 8，实际 %d", cfg.Storage.MaxDocumentSizeMB)
	}
	if cfg.Storage.MaxBSONDepth != 10 {
		t.Errorf("BSON 深度上限应被覆盖为 10，实际 %d", cfg.Storage.MaxBSONDepth)
	}
}

// TestLimitsValidation 验证非法限制值被拒绝。
func TestLimitsValidation(t *testing.T) {
	cfg := Default()
	cfg.Server.MaxBatchSize = 0
	if err := cfg.validate(); err == nil {
		t.Error("批量上限为 0 应校验失败")
	}

	cfg = Default()
	cfg.Storage.MaxDocumentSizeMB = -1
	if err := cfg.validate(); err == nil {
		t.Error("文档大小上限为负应校验失败")
	}

	cfg = Default()
	cfg.Storage.MaxBSONDepth = 0
	if err := cfg.validate(); err == nil {
		t.Error("BSON 深度上限为 0 应校验失败")
	}
}
