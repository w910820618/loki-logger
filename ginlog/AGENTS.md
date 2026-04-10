<!-- Parent: ../AGENTS.md -->
<!-- Generated: 2026-04-10 | Updated: 2026-04-10 -->

# ginlog

## Purpose
Gin HTTP 中间件，自动记录请求日志到 zap logger（同时输出到控制台和 Loki）。作为独立 sub-module 存在，不用 Gin 的项目不会被拖入 gin 依赖。

## Key Files

| File | Description |
|------|-------------|
| `go.mod` | 独立 go.mod，依赖 gin + 主模块 |
| `middleware.go` | `Middleware(logger *zap.Logger) gin.HandlerFunc` 实现 |
| `middleware_test.go` | 中间件单元测试 |

## For AI Agents

### Working In This Directory

- 这是独立 sub-module，有自己的 `go.mod`
- module 路径：`github.com/zhouyang/loki-logger/ginlog`
- 对外只暴露一个函数：`Middleware(logger *zap.Logger) gin.HandlerFunc`

### Middleware Logic

1. 请求开始时记录开始时间
2. 调用 `c.Next()`
3. 请求结束后记录：method, path, status, latency, client_ip, user_agent
4. 按 status code 选择日志级别：
   - `>= 500` → `logger.Error`
   - `>= 400` → `logger.Warn`
   - 其他 → `logger.Info`

### Testing Requirements

- 用 `httptest.NewServer` + `gin.New()` 测试
- 验证不同 status code 对应的日志级别

### Usage Example

```go
r := gin.New()
r.Use(ginlog.Middleware(log))
```

## Dependencies

### Internal
- `github.com/zhouyang/loki-logger` — 主模块提供的 `*zap.Logger`

### External
- `github.com/gin-gonic/gin` v1.10.0
- `go.uber.org/zap` v1.27.0

<!-- MANUAL: -->
