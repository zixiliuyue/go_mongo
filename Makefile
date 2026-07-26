# godb 项目 Makefile
# 提供构建、测试、静态检查、清理、运行等标准工程目标。
# 说明：Windows 下建议使用 Git Bash 或安装 GNU Make 运行本文件。

# ---- 可配置变量 ----
BINARY      := godb-server            # 可执行文件名
BIN_DIR     := bin                    # 构建产物目录
PKG         := ./...                  # 参与构建/测试的包
MAIN        := ./cmd/server           # 主程序入口
COVER_FILE  := coverage.out           # 覆盖率数据文件
COVER_HTML  := coverage.html          # 覆盖率 HTML 报告
CONFIG      := configs/config.yaml    # 默认配置文件

# 根据操作系统决定可执行文件后缀。
ifeq ($(OS),Windows_NT)
	EXT := .exe
else
	EXT :=
endif

.PHONY: all build test lint clean run fmt vet bench cover tidy help

# 默认目标：格式化 + 构建 + 测试。
all: fmt build test

## build: 编译项目，生成可执行文件到 bin/ 目录。
build:
	@echo ">> 编译项目..."
	go build -o $(BIN_DIR)/$(BINARY)$(EXT) $(MAIN)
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

## lint: 使用 go vet 与 golint 进行静态检查。
## 注意：golint 需通过 `go install golang.org/x/lint/golint@latest` 安装。
lint: vet
	@echo ">> 运行 golint 静态检查..."
	@golint $(PKG) || echo "提示: 若未安装 golint, 请执行 go install golang.org/x/lint/golint@latest"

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
	rm -rf $(BIN_DIR) $(COVER_FILE) $(COVER_HTML) data

## help: 显示可用目标列表。
help:
	@echo "可用目标:"
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## /  /'
