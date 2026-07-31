// Package config 负责数据库系统的配置管理。
//
// 配置来源优先级（从低到高）：
//  1. 代码内置默认值；
//  2. YAML 配置文件；
//  3. 环境变量（前缀 GODB_）。
//
// 高优先级来源会覆盖低优先级来源，方便在容器化部署时通过环境变量注入配置。
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config 是系统的顶层配置结构。
type Config struct {
	Server  ServerConfig  `yaml:"server"`  // 网络服务相关配置
	Storage StorageConfig `yaml:"storage"` // 存储引擎相关配置
	Log     LogConfig     `yaml:"log"`     // 日志相关配置
}

// ServerConfig 描述线路协议服务器的监听参数与安全限制。
type ServerConfig struct {
	Host           string `yaml:"host"`            // 监听地址
	Port           int    `yaml:"port"`            // 监听端口
	MaxConnections int    `yaml:"max_connections"` // 最大并发连接数
	MaxBatchSize   int    `yaml:"max_batch_size"`  // 批量操作（insert/update/delete）单次最大条数，默认 1000
	TLSEnable      bool   `yaml:"tls_enable"`      // 是否启用 TLS 加密传输
	TLSCertFile    string `yaml:"tls_cert_file"`   // TLS 证书文件路径（PEM 格式）
	TLSKeyFile     string `yaml:"tls_key_file"`    // TLS 私钥文件路径（PEM 格式）
	AuthEnable     bool   `yaml:"auth_enable"`     // 是否启用命令级鉴权（RBAC）
	TraceEnable    bool   `yaml:"trace_enable"`    // 是否启用命令级分布式追踪（默认关闭，排障用）
	OpBurst        int    `yaml:"op_burst"`        // per-connection 令牌桶容量（突发上限）；<=0 关闭限流
	OpRate         int    `yaml:"op_rate"`         // per-connection 每秒补充令牌数（限流速率）
	MonitorAddr    string `yaml:"monitor_addr"`    // HTTP 监控端点监听地址（如 ":8080"），为空则不启用
}

// StorageConfig 描述磁盘存储引擎的参数与数据限制。
type StorageConfig struct {
	DataDir           string `yaml:"data_dir"`             // 数据文件目录
	MaxDatafileMB     int    `yaml:"max_datafile_mb"`      // 单个数据文件的最大体积（MB），超过后滚动新文件
	MaxDocumentSizeMB int    `yaml:"max_document_size_mb"` // 单文档最大体积（MB），默认 16（MongoDB 标准上限）
	MaxBSONDepth      int    `yaml:"max_bson_depth"`       // BSON 嵌套最大深度，默认 20
	SyncOnWrite       bool   `yaml:"sync_on_write"`        // 每次写入是否强制 fsync，保证持久性但降低吞吐
	EnableWAL         bool   `yaml:"enable_wal"`           // 是否启用预写日志（WAL），提供更强的崩溃恢复保证
	PersistOplog      bool   `yaml:"persist_oplog"`        // 是否持久化 oplog（变更流/复制断点续读与崩溃恢复）
}

// LogConfig 描述日志输出参数。
type LogConfig struct {
	Level  string `yaml:"level"`  // 日志级别：debug/info/warn/error
	Format string `yaml:"format"` // 日志格式：text/json
}

// Default 返回一份带有合理默认值的配置。
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Host:           "127.0.0.1",
			Port:           27017,
			MaxConnections: 1000,
			MaxBatchSize:   1000,
		},
		Storage: StorageConfig{
			DataDir:           "./data",
			MaxDatafileMB:     128,
			MaxDocumentSizeMB: 16,
			MaxBSONDepth:      20,
			SyncOnWrite:       false,
		},
		Log: LogConfig{
			Level:  "info",
			Format: "text",
		},
	}
}

// Load 加载配置：先应用默认值，再合并 YAML 文件（若 path 非空且存在），
// 最后用环境变量覆盖。任何一步出错都会返回错误。
func Load(path string) (*Config, error) {
	cfg := Default()

	// 步骤一：若指定了文件路径，尝试读取并解析 YAML。
	if path != "" {
		if err := loadFromFile(cfg, path); err != nil {
			return nil, err
		}
	}

	// 步骤二：用环境变量覆盖，便于部署时动态调整。
	applyEnv(cfg)

	// 步骤三：校验最终配置的合法性。
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// loadFromFile 从 YAML 文件读取配置并合并到 cfg。
func loadFromFile(cfg *Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取配置文件失败: %w", err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return fmt.Errorf("解析配置文件失败: %w", err)
	}
	return nil
}

// applyEnv 读取以 GODB_ 为前缀的环境变量并覆盖对应配置项。
// 仅当环境变量存在时才覆盖，避免清空文件配置。
func applyEnv(cfg *Config) {
	if v := os.Getenv("GODB_SERVER_HOST"); v != "" {
		cfg.Server.Host = v
	}
	if v := os.Getenv("GODB_SERVER_PORT"); v != "" {
		if port, err := strconv.Atoi(v); err == nil {
			cfg.Server.Port = port
		}
	}
	if v := os.Getenv("GODB_SERVER_MAX_BATCH_SIZE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Server.MaxBatchSize = n
		}
	}
	if v := os.Getenv("GODB_STORAGE_MAX_DOCUMENT_SIZE_MB"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Storage.MaxDocumentSizeMB = n
		}
	}
	if v := os.Getenv("GODB_STORAGE_MAX_BSON_DEPTH"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Storage.MaxBSONDepth = n
		}
	}
	if v := os.Getenv("GODB_SERVER_TLS_ENABLE"); v != "" {
		cfg.Server.TLSEnable = strings.EqualFold(v, "true")
	}
	if v := os.Getenv("GODB_SERVER_TLS_CERT_FILE"); v != "" {
		cfg.Server.TLSCertFile = v
	}
	if v := os.Getenv("GODB_SERVER_TLS_KEY_FILE"); v != "" {
		cfg.Server.TLSKeyFile = v
	}
	if v := os.Getenv("GODB_SERVER_AUTH_ENABLE"); v != "" {
		cfg.Server.AuthEnable = strings.EqualFold(v, "true")
	}
	if v := os.Getenv("GODB_SERVER_TRACE_ENABLE"); v != "" {
		cfg.Server.TraceEnable = strings.EqualFold(v, "true")
	}
	if v := os.Getenv("GODB_SERVER_OP_BURST"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Server.OpBurst = n
		}
	}
	if v := os.Getenv("GODB_SERVER_OP_RATE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Server.OpRate = n
		}
	}
	if v := os.Getenv("GODB_SERVER_MONITOR_ADDR"); v != "" {
		cfg.Server.MonitorAddr = v
	}
	if v := os.Getenv("GODB_STORAGE_DATA_DIR"); v != "" {
		cfg.Storage.DataDir = v
	}
	if v := os.Getenv("GODB_STORAGE_SYNC_ON_WRITE"); v != "" {
		cfg.Storage.SyncOnWrite = strings.EqualFold(v, "true")
	}
	if v := os.Getenv("GODB_STORAGE_ENABLE_WAL"); v != "" {
		cfg.Storage.EnableWAL = strings.EqualFold(v, "true")
	}
	if v := os.Getenv("GODB_STORAGE_PERSIST_OPLOG"); v != "" {
		cfg.Storage.PersistOplog = strings.EqualFold(v, "true")
	}
	if v := os.Getenv("GODB_LOG_LEVEL"); v != "" {
		cfg.Log.Level = v
	}
	if v := os.Getenv("GODB_LOG_FORMAT"); v != "" {
		cfg.Log.Format = v
	}
}

// validate 校验配置项是否合法，尽早暴露错误配置。
func (c *Config) validate() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("非法的服务器端口: %d", c.Server.Port)
	}
	if c.Server.MaxConnections <= 0 {
		return fmt.Errorf("最大连接数必须为正数: %d", c.Server.MaxConnections)
	}
	if c.Storage.DataDir == "" {
		return fmt.Errorf("数据目录不能为空")
	}
	if c.Storage.MaxDatafileMB <= 0 {
		return fmt.Errorf("单文件大小上限必须为正数: %d", c.Storage.MaxDatafileMB)
	}
	if c.Server.MaxBatchSize <= 0 {
		return fmt.Errorf("批量操作上限必须为正数: %d", c.Server.MaxBatchSize)
	}
	if c.Storage.MaxDocumentSizeMB <= 0 {
		return fmt.Errorf("单文档大小上限必须为正数: %d", c.Storage.MaxDocumentSizeMB)
	}
	if c.Storage.MaxBSONDepth <= 0 {
		return fmt.Errorf("BSON 最大深度必须为正数: %d", c.Storage.MaxBSONDepth)
	}
	// TLS 校验：启用 TLS 时，证书和密钥文件路径必须同时非空。
	if c.Server.TLSEnable {
		if c.Server.TLSCertFile == "" || c.Server.TLSKeyFile == "" {
			return fmt.Errorf("启用 TLS 时，cert_file 和 key_file 均不能为空")
		}
	}
	return nil
}
