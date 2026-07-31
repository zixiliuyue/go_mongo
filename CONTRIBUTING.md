# 贡献指南（Contributing to godb）

感谢你对 godb 的关注！本文档说明如何参与贡献、代码规范与提交流程。godb 是一个用
Go 从零实现的、兼容 MongoDB 查询语法与线路协议的学习型数据库，欢迎以学习和工程
实践为目的的贡献。

## 目录

- [开发环境准备](#开发环境准备)
- [开发工作流](#开发工作流)
- [代码规范](#代码规范)
- [测试要求](#测试要求)
- [提交信息规范](#提交信息规范)
- [Pull Request 流程](#pull-request-流程)

## 开发环境准备

- Go 1.24+
- （可选）GNU Make、`golangci-lint`、`mongosh`
- 安装静态检查工具：`go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest`
- 启用 pre-commit 钩子（可选）：`pre-commit install`

克隆并验证环境：

```bash
git clone <repo-url> && cd go_mongo
make build   # 编译
make test    # 运行全部单元测试
```

## 开发工作流

1. 从 `main` 分支创建特性分支：`git checkout -b feat/your-feature`
2. 编写代码 + 对应测试（见[测试要求](#测试要求)）
3. 本地自检（必须全部通过）：
   ```bash
   make fmt    # gofmt -s 格式化
   make vet    # go vet 静态检查
   make lint   # golangci-lint 全面检查
   make test   # 单元测试 + 覆盖率
   ```
4. 提交并推送，发起 Pull Request

## 代码规范

- **格式化**：所有代码必须通过 `gofmt -s`。CI 会拒绝未格式化的代码。
- **静态检查**：必须通过 `go vet` 与 `golangci-lint`（配置见 `.golangci.yml`）。
- **注释语言**：本项目注释统一使用中文，导出符号必须有文档注释说明用途。
- **命名**：遵循 Go 官方风格（驼峰、导出符号首字母大写）；避免缩写歧义。
- **错误处理**：使用 `internal/errs` 统一错误码；不得静默吞掉关键路径错误（应记录日志或返回）。
- **分层原则**：遵循既有分层（server → engine → query/storage），不得跨层直接依赖；
  面向接口编程，便于测试替换。
- **最小改动**：只做与任务直接相关的改动，避免顺手重构无关代码。

## 测试要求

- 新增功能必须附带单元测试，覆盖**正常流程、边界条件、异常场景**三类。
- 修复缺陷必须附带能复现该缺陷的回归测试。
- 涉及并发的代码需通过 `make test-race`（竞态检测）。
- 提交前整体覆盖率不得下降（当前基线约 89%+）。
- 性能敏感改动应附带基准测试（`Benchmark*`），并在 PR 中给出优化前后对比数据。

## 提交信息规范

采用 [Conventional Commits](https://www.conventionalcommits.org/) 风格：

```
<类型>(<可选范围>): <简短描述>

<可选正文：解释“为什么”而非“做了什么”>
```

常用类型：

| 类型 | 含义 |
|------|------|
| `feat` | 新功能 |
| `fix` | 缺陷修复 |
| `perf` | 性能优化 |
| `refactor` | 重构（不改变外部行为） |
| `test` | 新增/修改测试 |
| `docs` | 文档 |
| `chore` | 构建/工具/依赖等杂项 |

示例：`feat(engine): 为 _id 等值查询增加主键直取快路径`

## Pull Request 流程

1. PR 标题遵循提交信息规范。
2. PR 描述需包含：解决的问题、实现思路、测试方式、（如涉及性能）基准对比数据。
3. 确保 CI 全部通过（格式化、vet、race 测试、构建）。
4. 一个 PR 聚焦一件事，便于评审。
5. 评审通过后由维护者合并。

再次感谢你的贡献！
