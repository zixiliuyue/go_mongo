# godb 项目 Makefile
# 提供构建、测试、静态检查、清理、运行等标准工程目标。
# 说明：Windows 下建议使用 Git Bash 或安装 GNU Make 运行本文件。

# ---- 可配置变量 ----
# 注意：Make 会把 `:=` 赋值行中井号前的空白一并计入变量值，
# 因此这些变量的注释单独放在各自上一行，避免行尾空白污染路径。
# 可执行文件名
BINARY      := godb-server
# 构建产物目录
BIN_DIR     := bin
# 参与构建/测试的包
PKG         := ./...
# 主程序入口
MAIN        := ./cmd/server
# 覆盖率数据文件
COVER_FILE  := coverage.out
# 覆盖率 HTML 报告
COVER_HTML  := coverage.html
# 默认配置文件
CONFIG      := configs/config.yaml
# 基准结果基线文件（用于回归对比）
BENCH_BASE  := bench-baseline.txt
# 基准结果当前文件
BENCH_NEW   := bench-new.txt
# 版本信息（通过 ldflags 注入到二进制，供 -version 输出）
VERSION     := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT      := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_TIME  := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# 注入 main 包的构建变量
LDFLAGS     := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildTime=$(BUILD_TIME)

# 根据操作系统决定可执行文件后缀。
ifeq ($(OS),Windows_NT)
	EXT := .exe
else
	EXT :=
endif

.PHONY: all build test lint clean run fmt vet bench bench-base bench-diff fuzz cover tidy help docker-build docker-run

# 默认目标：格式化 + 构建 + 测试。
all: fmt build test

## build: 编译项目，生成可执行文件到 bin/ 目录（注入版本信息）。
build:
	@echo ">> 编译项目..."
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY)$(EXT) $(MAIN)
	@echo ">> 构建完成: $(BIN_DIR)/$(BINARY)$(EXT)"

## test: 运行全部单元测试并生成覆盖率报告。
test:
	@echo ">> 运行单元测试并统计覆盖率..."
	go test -coverprofile=$(COVER_FILE) -covermode=atomic ./internal/...
	go tool cover -func=$(COVER_FILE) | tail -n 1

## test-race: 使用竞态检测器运行测试（需 CGO_ENABLED=1 且已安装 C 编译器）。
test-race:
	@echo ">> 使用 -race 运行测试..."
	CGO_ENABLED=1 go test -race ./internal/...

## cover: 基于覆盖率数据生成 HTML 可视化报告。
cover: test
	@echo ">> 生成 HTML 覆盖率报告..."
	go tool cover -html=$(COVER_FILE) -o $(COVER_HTML)
	@echo ">> 报告已生成: $(COVER_HTML)"

## lint: 使用 golangci-lint 进行全面的静态代码检查。
## 先运行 go vet，再执行 golangci-lint 配置中启用的全部检查器。
lint: vet
	@echo ">> 运行 golangci-lint 静态检查..."
	@which golangci-lint >/dev/null 2>&1 || { echo "错误: 请先安装 golangci-lint, 参见 https://golangci-lint.run/usage/install/"; exit 1; }
	golangci-lint run ./...

## vet: 运行 go vet 检查常见错误。
vet:
	@echo ">> 运行 go vet..."
	go vet $(PKG)

## fmt: 使用 gofmt 格式化全部源码。
fmt:
	@echo ">> 格式化代码..."
	gofmt -s -w .

## bench: 运行基准测试。
bench:
	@echo ">> 运行基准测试..."
	go test -bench=. -benchmem -run=^$$ ./internal/engine/

## bench-base: 运行基准并保存为基线（bench-baseline.txt），供后续回归对比。
bench-base:
	@echo ">> 运行基准并保存为基线: $(BENCH_BASE)"
	go test -bench=. -benchmem -run=^$$ -count=5 ./internal/engine/ | tee $(BENCH_BASE)
	@echo ">> 基线已保存。修改代码后运行 'make bench-diff' 对比。"

## bench-diff: 运行当前基准并与基线对比（优先用 benchstat，未安装则给出提示）。
bench-diff:
	@test -f $(BENCH_BASE) || { echo "错误: 未找到基线 $(BENCH_BASE)，请先运行 'make bench-base'"; exit 1; }
	@echo ">> 运行当前基准: $(BENCH_NEW)"
	go test -bench=. -benchmem -run=^$$ -count=5 ./internal/engine/ | tee $(BENCH_NEW)
	@if which benchstat >/dev/null 2>&1; then \
		echo ">> benchstat 对比（baseline vs new）:"; \
		benchstat $(BENCH_BASE) $(BENCH_NEW); \
	else \
		echo ">> 提示: 安装 benchstat 可获得统计显著性对比:"; \
		echo "     go install golang.org/x/perf/cmd/benchstat@latest"; \
		echo ">> 基线与当前结果已分别保存到 $(BENCH_BASE) 与 $(BENCH_NEW)"; \
	fi

## fuzz: 运行模糊测试（默认每个目标 30s，可用 FUZZTIME 覆盖）。
fuzz:
	@echo ">> 运行模糊测试（每个目标 $(or $(FUZZTIME),30s)）..."
	go test -run=^$$ -fuzz=FuzzBSONRoundTrip -fuzztime=$(or $(FUZZTIME),30s) ./internal/engine/
	go test -run=^$$ -fuzz=FuzzCompileFilter -fuzztime=$(or $(FUZZTIME),30s) ./internal/query/
	go test -run=^$$ -fuzz=FuzzParseMessage -fuzztime=$(or $(FUZZTIME),30s) ./internal/wire/

## run: 编译并运行服务器（使用默认配置文件）。
run: build
	@echo ">> 启动服务器..."
	$(BIN_DIR)/$(BINARY)$(EXT) -config $(CONFIG)

## tidy: 整理并校验依赖。
tidy:
	go mod tidy

## clean: 清理构建产物与临时文件。
clean:
	@echo ">> 清理构建产物..."
	go clean
	rm -rf $(BIN_DIR) $(COVER_FILE) $(COVER_HTML) data $(BENCH_BASE) $(BENCH_NEW)

## docker-build: 使用 Docker 构建镜像。
docker-build:
	@echo ">> 构建 Docker 镜像..."
	docker build -t godb:latest -t godb:$(shell git rev-parse --short HEAD) .

## docker-run: 以 Docker 方式运行服务器（默认配置）。
docker-run: docker-build
	@echo ">> 启动 Docker 容器..."
	docker run -p 27017:27017 -v $(shell pwd)/data:/data godb:latest

## help: 显示可用目标列表。
help:
	@echo "可用目标:"
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## /  /'
