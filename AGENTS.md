<!-- Generated: 2026-04-10 | Updated: 2026-04-10 -->

# loki-logger

## Purpose
Go 通用日志库，提供统一的 zap 日志门面，底层自动完成「控制台 + Loki」双输出。其他 Go 服务通过 `go get github.com/zhouyang/loki-logger` 引入后一行代码初始化。技术栈：Go 1.22 + zap 1.27 + 标准库 net/http（零外部依赖推送 Loki）。

## Key Files

| File | Description |
|------|-------------|
| `logger.go` | 唯一对外入口：`New(Config) (*zap.Logger, func(), error)` |
| `config.go` | Config 结构体 + 默认值 + 环境变量加载 |
| `loki_core.go` | `zapcore.Core` 实现，编码日志并投递到 channel |
| `loki_client.go` | Loki HTTP 推送客户端（后台 goroutine + 批量 + 重试） |
| `loki_batch.go` | 批量缓冲逻辑（从 client 中拆出，便于测试） |
| `label.go` | 标签策略 + 高基数守卫 |
| `logger_test.go` | 单元测试 |
| `integration_test.go` | 集成测试（`//go:build integration`） |
| `docker-compose.yaml` | Loki + Grafana 本地开发环境 |
| `loki-config.yaml` | Loki 单机配置 |
| `grafana-datasources.yaml` | Grafana 自动配置 Loki 数据源 |
| `go.mod` | Go module 定义 |
| `README.md` | 使用文档 |
| `CLAUDE.md` | AI 开发指南 |

## Subdirectories

| Directory | Purpose |
|-----------|---------|
| `ginlog/` | Gin HTTP 中间件（独立 sub-module，避免拖入 gin 依赖）(see `ginlog/AGENTS.md`) |

## Architecture

```
调用方: logger.Info("msg", zap.String("k","v"))
         │
    ┌─────┴─────┐
    │ zap.Logger │
    └─────┬─────┘
          │
  ┌───────┴────────┐
  │ zapcore.NewTee  │
  └───┬────────┬───┘
      │        │
┌─────┴──┐  ┌──┴──────────┐
│Console │  │  LokiCore    │
│Core    │  │(loki_core.go)│
└────────┘  └──────┬──────┘
                   │ channel (非阻塞)
            ┌──────┴──────┐
            │ loki_client  │
            │ 后台goroutine │
            └──────┬──────┘
                   │ 批量 HTTP POST JSON
                   ▼
            ┌────────────┐
            │ Loki Server│
            └────────────┘
```

## Data Flow

1. 调用方调用 `logger.Info("msg", fields...)`
2. zap 把 Entry + Fields 传给 `zapcore.NewTee` 的两个 Core
3. ConsoleCore 同步输出到 stdout
4. LokiCore：提取 level 标签 → JSON 编码 → 写入 channel（非阻塞）
5. 后台 goroutine：channel 读取 → 按标签分组 → 达到 BatchSize 或 BatchWait 时 flush
6. HTTP POST 到 Loki，失败指数退避重试

## For AI Agents

### Working In This Directory

- 对外只暴露 3 个东西：`New(Config) (*zap.Logger, func(), error)`、`Config` 结构体、`ginlog.Middleware()`
- 内部类型全部小写不导出
- 文件名 snake_case.go，结构体 PascalCase（导出）或 camelCase（内部）

### Critical Constraints

1. **标签策略** — 只有 app/env/level + 用户静态标签做 Loki 标签；所有 zap Field 放正文 JSON
2. **非阻塞写入** — `select { case ch <- entry: default: dropCount++ }`，宁可丢日志不阻塞业务
3. **避免循环** — loki_client 内部错误只用 `fmt.Fprintf(os.Stderr, ...)`，绝不用 zap
4. **immutable Core** — `With()` 必须返回新实例，不能修改原 Core
5. **连接复用** — 响应体必须 `io.Copy(io.Discard, resp.Body)` 读完
6. **时间戳格式** — Loki 要求字符串格式纳秒 Unix 时间戳，不能是 int
7. **高基数黑名单** — user_id, request_id, trace_id, ip, order_id, session_id, token, email

### Common Pitfalls

- zapcore.Core.With() 修改原实例 → 并发 bug
- loki_client 内部用 zap 记录错误 → 死循环
- 忘记读取 HTTP response body → TCP 连接泄露
- JSON encoder 不是并发安全的 → 每次 Write 需要 clone
- Loki 时间戳用 int 而非 string → Loki 返回 400

### Implementation Order

config → label → loki_client + loki_batch → loki_core → logger → ginlog → tests

### Testing Requirements

- 单元测试用 `httptest.NewServer` 模拟 Loki，不用外部 mock 框架
- 集成测试用 `//go:build integration` 标记，需要本地 Loki 实例
- 测试 channel 背压时用容量很小的 channel + 阻塞的 mock server

### Build & Test Commands

```bash
go test ./... -v -count=1                           # 单元测试
docker compose up -d && go test ./... -tags=integration -v -count=1  # 集成测试
go build ./...                                       # 构建检查
golangci-lint run                                    # lint
```

## Dependencies

### External
- `go.uber.org/zap` v1.27.0 — 结构化日志框架
- `go.uber.org/multierr` v1.11.0 — zap 间接依赖
- `github.com/gin-gonic/gin` v1.10.0 — 仅 ginlog sub-module 需要

### Internal
- 无其他外部依赖，Loki 客户端完全基于标准库 `net/http` + `encoding/json`

## Module Structure

| Module | Path | Dependencies |
|--------|------|-------------|
| 主模块 | `github.com/zhouyang/loki-logger` | zap |
| Gin 中间件 | `github.com/zhouyang/loki-logger/ginlog` | gin + 主模块 |

<!-- MANUAL: -->
