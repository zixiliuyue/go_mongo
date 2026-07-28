# 部署与运维指南

## 环境要求

| 项目 | 要求 |
|------|------|
| Go 版本 | 1.24+ |
| 操作系统 | Linux / macOS / Windows |
| 架构 | amd64 / arm64 |
| 磁盘 | 推荐 SSD（日志结构存储对顺序写入友好） |
| 内存 | 最低 64MB，推荐 256MB+（取决于 keydir 大小） |

---

## 编译构建

### 从源码构建

```bash
# 克隆仓库
git clone https://github.com/gomongo/godb.git
cd godb

# 格式化代码
make fmt

# 编译二进制（输出到 bin/godb-server）
make build

# 可选：交叉编译
GOOS=linux GOARCH=amd64 make build
GOOS=linux GOARCH=arm64 make build
```

### Makefile 目标

| 目标 | 说明 |
|------|------|
| `make build` | 编译项目，生成可执行文件到 `bin/` 目录 |
| `make test` | 运行全部单元测试并输出覆盖率 |
| `make cover` | 生成 HTML 覆盖率报告 |
| `make lint` | 运行 golangci-lint 静态检查 |
| `make fmt` | 使用 gofmt 格式化全部源码 |
| `make vet` | 运行 go vet 检查常见错误 |
| `make bench` | 运行基准测试 |
| `make run` | 编译并启动服务器 |
| `make clean` | 清理构建产物 |
| `make tidy` | 整理依赖 |
| `make docker-build` | 构建 Docker 镜像 |
| `make docker-run` | 构建并启动 Docker 容器 |

---

## Docker 部署

### 构建镜像

项目使用多阶段 Dockerfile 构建，最终镜像基于 Alpine 3.20，以非 root 用户运行。

```bash
# 构建镜像
docker build -t godb:latest .

# 或通过 Makefile
make docker-build
```

### 运行容器

```bash
# 基本运行
docker run -d \
  --name godb \
  -p 27017:27017 \
  godb:latest

# 挂载数据目录（持久化）
docker run -d \
  --name godb \
  -p 27017:27017 \
  -v /path/to/data:/app/data \
  godb:latest

# 通过环境变量配置
docker run -d \
  --name godb \
  -p 27017:27017 \
  -v /path/to/data:/app/data \
  -e GODB_SERVER_HOST=0.0.0.0 \
  -e GODB_LOG_LEVEL=debug \
  godb:latest
```

### Docker Compose

创建 `docker-compose.yml`：

```yaml
version: "3.9"

services:
  godb:
    image: godb:latest
    build:
      context: .
      dockerfile: Dockerfile
    container_name: godb
    ports:
      - "27017:27017"
    volumes:
      - godb-data:/app/data
      - ./configs/config.yaml:/app/config.yaml
    environment:
      - GODB_SERVER_HOST=0.0.0.0
      - GODB_SERVER_PORT=27017
      - GODB_LOG_LEVEL=info
      - GODB_LOG_FORMAT=json
    restart: unless-stopped
    healthcheck:
      test: ["CMD", "nc", "-z", "localhost", "27017"]
      interval: 30s
      timeout: 5s
      retries: 3

volumes:
  godb-data:
```

启动：

```bash
docker-compose up -d
```

---

## 配置参考

godb 支持 YAML 配置文件 + 环境变量（`GODB_` 前缀）两种配置方式，环境变量优先级高于配置文件。

### 配置文件路径

- 默认搜索路径：通过 `-config` 命令行参数指定
- 命令行示例：`./godb-server -config /etc/godb/config.yaml`

### 完整配置项

| 配置项 | 环境变量 | 类型 | 默认值 | 说明 |
|--------|----------|------|--------|------|
| `server.host` | `GODB_SERVER_HOST` | string | `127.0.0.1` | 监听地址，生产环境建议设为 `0.0.0.0` |
| `server.port` | `GODB_SERVER_PORT` | int | `27017` | 监听端口，与 MongoDB 默认端口一致 |
| `server.max_connections` | — | int | `1000` | 最大并发连接数，超过后拒绝新连接 |
| `server.tls_enable` | — | bool | `false` | 是否启用 TLS 加密传输 |
| `server.tls_cert_file` | — | string | `""` | TLS 证书文件路径（PEM 格式） |
| `server.tls_key_file` | — | string | `""` | TLS 私钥文件路径（PEM 格式） |
| `storage.data_dir` | `GODB_STORAGE_DATA_DIR` | string | `./data` | 数据文件目录 |
| `storage.max_datafile_mb` | — | int | `128` | 单个数据文件上限（MB），超过后滚动新文件 |
| `storage.sync_on_write` | `GODB_STORAGE_SYNC_ON_WRITE` | bool | `false` | 每次写入是否强制 fsync |
| `log.level` | `GODB_LOG_LEVEL` | string | `info` | 日志级别：`debug` / `info` / `warn` / `error` |
| `log.format` | `GODB_LOG_FORMAT` | string | `text` | 日志格式：`text` 或 `json` |

### 默认配置文件

```yaml
# configs/config.yaml
server:
  host: 127.0.0.1
  port: 27017
  max_connections: 1000
  # tls_enable: false
  # tls_cert_file: ""
  # tls_key_file: ""

storage:
  data_dir: ./data
  max_datafile_mb: 128
  sync_on_write: false

log:
  level: info
  format: text
```

---

## TLS/HTTPS 配置指南

godb 支持通过 TLS 1.2+ 加密客户端与服务器之间的通信。启用 TLS 后，所有传输数据全程加密，防止中间人攻击。

### 生成自签名证书

```bash
# 生成 2048 位 RSA 私钥
openssl genrsa -out server.key 2048

# 生成自签名证书（有效期 365 天）
openssl req -new -x509 -days 365 \
  -key server.key \
  -out server.crt \
  -subj "/CN=localhost" \
  -addext "subjectAltName=DNS:localhost,IP:127.0.0.1"

# 查看证书内容
openssl x509 -in server.crt -text -noout
```

### 配置 TLS

编辑 `configs/config.yaml` 或通过环境变量设置：

```yaml
server:
  host: 0.0.0.0
  port: 27017
  tls_enable: true
  tls_cert_file: /etc/godb/certs/server.crt
  tls_key_file: /etc/godb/certs/server.key
```

### 安全注意事项

- 服务端强制最低 TLS 1.2（`tls.MinVersion = tls.VersionTLS12`），禁用 SSLv3 / TLS 1.0 / TLS 1.1
- 生产环境应使用由受信任 CA 签发的证书，而非自签名证书
- 确保证书和私钥文件的权限为 600 或更严格

### 客户端连接

```bash
# mongosh 连接 TLS 服务
mongosh "mongodb://localhost:27017" --tls --tlsAllowInvalidCertificates

# Go 驱动连接 TLS 服务
# 使用标准 mongodb URI，驱动自动协商 TLS
client, _ := mongo.Connect(ctx, options.Client().ApplyURI("mongodb://localhost:27017").SetTLSConfig(&tls.Config{
    InsecureSkipVerify: true, // 自签名证书时使用
}))
```

---

## 监控

### 性能指标

godb 内置轻量级性能监控，通过原子操作实现无锁计数，适合高并发场景。每 30 秒自动输出一次指标快照到日志。

**指标字段说明：**

| 字段 | 类型 | 说明 |
|------|------|------|
| `insert` | int64 | 累计插入操作数 |
| `find` | int64 | 累计查询操作数 |
| `update` | int64 | 累计更新操作数 |
| `delete` | int64 | 累计删除操作数 |
| `errors` | int64 | 累计错误数 |
| `avg_latency` | duration | 平均操作延迟 |
| `p50` | duration | P50 中位数延迟 |
| `p90` | duration | P90 延迟（90% 请求在此延迟以内） |
| `p99` | duration | P99 延迟（99% 请求在此延迟以内） |
| `total_ops` | int64 | 总操作数 |

**日志输出示例：**

```
2024/01/01 12:00:00 INFO 性能指标快照
    insert=1024
    find=4096
    update=512
    delete=128
    errors=3
    avg_latency=1.2ms
    p50=500µs
    p90=2.5ms
    p99=10ms
    total_ops=5760
```

### P50/P90/P99 分位数说明

延迟分位数通过累积直方图估算，桶边界覆盖从 1µs 到 10s 的范围，满足 APM 监控的典型需求。桶边界如下：

```
0.001ms, 0.005ms, 0.01ms, 0.05ms, 0.1ms, 0.5ms,
1ms, 5ms, 10ms, 50ms, 100ms, 500ms,
1s, 5s, 10s
```

### 日志格式

支持 text 和 json 两种格式，json 格式便于对接日志收集系统（如 ELK、Splunk）：

```json
{"time":"2024-01-01T12:00:00Z","level":"INFO","msg":"性能指标快照","insert":1024,"find":4096,"update":512,"delete":128,"errors":3,"avg_latency":"1.2ms","p50":"500µs","p90":"2.5ms","p99":"10ms","total_ops":5760}
```

---

## 优雅关闭

godb 在收到 `SIGINT` 或 `SIGTERM` 信号时执行优雅关闭流程：

1. 停止接收新连接
2. 等待所有在途请求处理完成（通过 `sync.WaitGroup`）
3. 刷盘（`store.Sync()`）确保数据持久化
4. 关闭所有文件句柄并退出

```bash
# 优雅停止（推荐）
kill -SIGTERM <godb_pid>

# 或使用 docker stop
docker stop godb
```

---

## 运维最佳实践

### 数据目录

- 将数据目录挂载到独立磁盘或 SSD 上，避免与系统盘争抢 I/O
- 定期监控磁盘使用量，日志结构存储的磁盘占用会随时间增长
- 数据文件的命名格式为 `000000.data`、`000001.data`，按编号递增

### Compaction（压缩）

日志结构存储采用追加写，被覆盖或删除的记录仍占用磁盘空间。`Compact()` 操作将所有有效记录重写到新文件，回收磁盘空间。

**建议：**

- 在低峰期执行压缩（如凌晨）
- 压缩会短暂阻塞读写（持有写锁），建议在业务低峰期进行
- 通过调用 `Store.Compact()` 手动触发（当前版本未提供自动压缩调度）

```go
// 在代码中手动触发压缩
if store, ok := store.(*storage.Store); ok {
    if err := store.Compact(); err != nil {
        log.Printf("压缩失败: %v", err)
    }
}
```

### sync_on_write 权衡

| 设置 | 优点 | 缺点 | 适用场景 |
|------|------|------|----------|
| `false`（默认） | 写入吞吐高 | 断电可能丢失最后写入的数据 | 开发环境、可容忍少量数据丢失的生产环境 |
| `true` | 每次写入都 fsync，数据不丢失 | 写入吞吐显著降低 | 金融、交易等对数据持久性要求高的场景 |

### max_connections 调优

- 默认值 1000 适合大多数场景
- 每个连接对应一个 goroutine，连接数过高会增加内存和调度开销
- 连接数超过上限时，服务器会直接拒绝新连接，实现背压保护
- 建议根据服务器内存和预期并发调整

### 生产环境部署检查清单

- [ ] 监听地址设为 `0.0.0.0`（如需外部访问）
- [ ] 配置合适的 `max_connections`
- [ ] 数据目录挂载到持久化存储
- [ ] 配置 TLS 证书（生产环境建议使用 CA 签发证书）
- [ ] 日志格式设为 `json` 以便对接日志系统
- [ ] 配置日志轮转（如使用 logrotate）
- [ ] 设置系统监控（CPU、内存、磁盘、网络）
- [ ] 定期执行 compaction 回收磁盘空间

---

## 故障排查

### 常见问题

| 问题 | 可能原因 | 解决方法 |
|------|----------|----------|
| 端口被占用 | 已有进程监听同一端口 | 检查 `lsof -i :27017`，修改配置中的端口 |
| 连接被拒绝 | 服务器未启动或监听地址错误 | 检查 `server.host` 配置，确保服务已启动 |
| 写入超时 | `sync_on_write=true` 导致 I/O 瓶颈 | 考虑关闭 sync_on_write 或使用 SSD |
| 磁盘空间不足 | 未执行 compaction | 执行 `Compact()` 回收空间，增大磁盘容量 |
| 连接数超限 | 客户端连接数超过 `max_connections` | 增大 `max_connections` 或减少客户端连接池大小 |
| mongosh 连接失败 | 协议版本不兼容 | 确认服务器版本，使用 MongoDB 6.0+ 驱动 |
| 数据文件损坏 | 磁盘故障或非正常关闭 | CRC 校验失败会跳过损坏记录，尝试从备份恢复 |

### 查看日志

```bash
# 默认日志格式（text）
./godb-server -config configs/config.yaml 2>&1

# JSON 格式日志
GODB_LOG_FORMAT=json ./godb-server -config configs/config.yaml

# Docker 日志
docker logs godb
docker logs -f godb  # 实时输出
```

### 调试模式

```bash
# 启用 debug 日志级别
GODB_LOG_LEVEL=debug ./godb-server -config configs/config.yaml
```

### 健康检查

```bash
# 使用 mongosh 检查
mongosh mongodb://localhost:27017 --eval "db.ping()"

# 使用 Go 驱动检查
# 参考 API.md 中的 Go 驱动 ping 示例

# 使用 TCP 端口检查
nc -zv localhost 27017
```