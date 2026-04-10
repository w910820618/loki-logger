# loki-logger

Go 通用日志库：统一的 zap 门面 + 控制台/Loki 双输出。一行 `New()` 完成初始化，业务代码只面对标准 `*zap.Logger`。

> 本文件的目的：让 Claude（或其他 AI 编码代理）在被要求"把这个库集成到某个 Go 服务"时，能够零猜测地完成接入。

---

## 一、组件定位

| 项目 | 值 |
|---|---|
| Module path | `github.com/w910820618/loki-logger` |
| Gin 子模块 | `github.com/w910820618/loki-logger/ginlog` |
| Go 版本 | `go 1.25.0` |
| 直接依赖 | `go.uber.org/zap` v1.27 |
| 对外 API | `logger.New(Config) (*zap.Logger, func(), error)` + `Config` + `ginlog.Middleware(*zap.Logger)` |
| 输出 | 控制台（始终）+ Loki HTTP push（可选，后台 goroutine 批量推送） |

**核心理念**：
- 业务代码拿到的是原生 `*zap.Logger`，不发明自定义接口。
- Loki 标签只用 `app` / `env` / `level` + 用户配置的静态标签。所有 zap field 走日志正文 JSON。
- 高基数字段（user_id / request_id / trace_id / ip / order_id / session_id / token / email）即使被传入 `LokiLabels` 也会被自动丢弃 + 警告。
- 非阻塞写入：推送背压时丢日志而不是阻塞业务。

---

## 二、Claude 集成 Checklist

当用户说"把 loki-logger 接入到 X 服务"时，按以下步骤执行：

### Step 1 — 添加依赖

```bash
cd <target-service>
go get github.com/w910820618/loki-logger@latest
# 如果是 Gin 服务并且需要 HTTP 中间件
go get github.com/w910820618/loki-logger/ginlog@latest
go mod tidy
```

私有仓库注意事项（如果库变成私有）：
- 设置 `GOPRIVATE=github.com/w910820618/*`
- Dockerfile 中需要注入 `GITHUB_TOKEN` 并配置 `git config --global url."https://...".insteadOf "https://github.com/"`

### Step 2 — 在 main.go 初始化

**最小可用范例**（必须放在 `main()` 最前面）：

```go
package main

import (
	"log"
	"os"

	logger "github.com/w910820618/loki-logger"
)

func main() {
	zlog, cleanup, err := logger.New(logger.Config{
		AppName: "identity-service",      // 必填，会成为 Loki 的 app 标签
		Env:     os.Getenv("RAILWAY_ENVIRONMENT_NAME"), // dev/staging/prod
		Level:   "info",
		LokiURL: os.Getenv("LOKI_URL"),   // 例如 http://loki:3100/loki/api/v1/push
	})
	if err != nil {
		log.Fatalf("init logger: %v", err)
	}
	defer cleanup() // 必须 defer，否则进程退出时缓冲区里的日志会丢

	zlog.Info("service started", zap.String("port", "8080"))
}
```

**禁用 Loki 的本地开发模式**：

```go
falseVal := false
zlog, cleanup, err := logger.New(logger.Config{
	AppName:     "identity-service",
	Development: true,         // 控制台彩色输出 + debug 级别
	LokiEnabled: &falseVal,    // 注意 *bool，nil 默认为 true
})
```

### Step 3 — 在 Gin 服务中挂载中间件（可选）

```go
import ginlog "github.com/w910820618/loki-logger/ginlog"

r := gin.New()
r.Use(gin.Recovery())
r.Use(ginlog.Middleware(zlog))   // 替代 gin.Logger()
```

中间件会自动记录：`method`、`path`、`status`、`latency`、`client_ip`、`user_agent`，并按 status 自动选择 info/warn/error 级别。

### Step 4 — 替换业务代码中已有的日志调用

如果服务原本用：
- `log.Println(...)` / `log.Printf(...)` → 替换为 `zlog.Info(...)` / `zlog.Sugar().Infof(...)`
- `fmt.Println(...)` 用作日志的 → 同上
- 其他 zap logger 实例 → 注入这个 zlog 即可

**绝对不要**把 `user_id`、`order_id`、`trace_id` 等高基数字段塞进 `LokiLabels`，作为 `zap.Field` 写入正文即可：

```go
zlog.Info("user login",
	zap.String("user_id", uid),    // 进入日志正文 JSON ✓
	zap.String("trace_id", tid),
)
```

### Step 5 — 环境变量约定

库会自动读取以下环境变量（仅在 `Config` 中对应字段为空时生效）：

| 环境变量 | 对应字段 | 说明 |
|---|---|---|
| `LOG_APP_NAME` | `AppName` | 应用名 |
| `LOG_ENV` | `Env` | 环境名 |
| `LOG_LEVEL` | `Level` | debug/info/warn/error/fatal |
| `LOG_LOKI_URL` | `LokiURL` | Loki push 端点 |
| `LOG_LOKI_USERNAME` | `LokiUsername` | Basic Auth 用户名 |
| `LOG_LOKI_PASSWORD` | `LokiPassword` | Basic Auth 密码 |
| `LOG_LOKI_TENANT_ID` | `LokiTenantID` | 多租户 X-Scope-OrgID |
| `LOG_LOKI_BATCH_SIZE` | `LokiBatchSize` | 批量大小，默认 100 |
| `LOG_LOKI_BATCH_WAIT` | `LokiBatchWait` | 批量超时，默认 1s |
| `LOG_LOCAL_OUTPUT` | `LocalOutput` | stdout/stderr/文件路径 |

集成时建议在目标服务的部署文档/Railway 变量中至少配置 `LOG_LOKI_URL`（其他用代码默认值即可）。

---

## 三、Config 完整字段参考

```go
type Config struct {
    AppName string                 // 必填
    Env     string                 // 默认 "dev"
    Level   string                 // 默认 "info"

    LokiEnabled       *bool         // 默认 true (nil 视为 true)
    LokiURL           string        // LokiEnabled=true 时必填
    LokiUsername      string        // 可选 Basic Auth
    LokiPassword      string
    LokiTenantID      string        // X-Scope-OrgID
    LokiLabels        map[string]string // 静态标签，禁止高基数 key
    LokiBatchSize     int           // 默认 100
    LokiBatchWait     time.Duration // 默认 1s
    LokiMaxRetries    int           // 默认 3
    LokiRetryBaseWait time.Duration // 默认 500ms (指数退避基数)

    LocalOutput string  // "stdout"/"stderr"/文件路径，默认 stdout
    CallerSkip  int     // 默认 0
    Development bool    // 默认 false；true = 控制台彩色 encoder
}
```

---

## 四、集成时常见错误（Claude 必读）

| 错误 | 后果 | 正确做法 |
|---|---|---|
| 忘记 `defer cleanup()` | 进程退出时 Loki 缓冲区里的日志全部丢失 | `defer cleanup()` 紧跟在 `New()` 之后 |
| 把 `LokiEnabled` 直接写 `false` | 编译错误，字段是 `*bool` | `f := false; cfg.LokiEnabled = &f` |
| 把 `user_id` 放进 `LokiLabels` | 触发库内警告，标签被丢弃 | 用 `zap.String("user_id", ...)` 写入正文 |
| 在 Loki 不可达的环境忘了禁用 | 启动正常但 stderr 一直刷推送失败 | 本地开发设 `LokiEnabled=&false` 或不设 `LOG_LOKI_URL` |
| 在 Dockerfile 用 `go 1.22` 镜像 | 库要求 `go 1.25.0`，build 失败 | 用 `golang:1.25-alpine` 或更高 |
| 同时 import 主模块和 ginlog 但只 `go get` 主模块 | `go mod tidy` 报 missing | ginlog 是独立 sub-module，必须单独 `go get` |
| 在非 Gin 项目里 import ginlog | 把 gin + 30 个依赖拖进项目 | 不需要 HTTP 中间件就别 import ginlog |

---

## 五、集成完成的验收标准

接入后请验证以下几点都通过：

- [ ] `go build ./...` 通过
- [ ] `go vet ./...` 无新增告警
- [ ] 启动服务后 stdout 能看到 JSON 格式日志（非 Development 模式）
- [ ] `defer cleanup()` 已就位
- [ ] 原有的 `log.*` / `fmt.Print*` 形式的日志已全部迁移
- [ ] 高基数字段没有出现在 `LokiLabels` 中
- [ ] 如果是 Gin 服务，`ginlog.Middleware` 已替换 `gin.Logger()`
- [ ] 部署平台（Railway 等）已配置 `LOG_LOKI_URL`（生产环境）

---

## 六、子包：`lokitee` —— 非侵入式 stdout 拦截

适用场景：项目已有自己的 zap/zerolog/slog 日志器（例如 `zap-otel-logger`），**不想改动它**，只想把它的 stdout 输出**额外**打到 Loki 一份。

### 工作原理

```
your zap.Logger ──写──→ os.Stdout (= pipe)
                            │
                ┌───────────┴───────────┐
                ▼                       ▼
          原始 stdout              Loki HTTP push
        (容器日志保留)          (复用现有日志库零修改)
```

`StdoutTee()` 用 `os.Pipe()` 替换 `os.Stdout`，后台 goroutine 同时把每行写回原始 stdout（保证容器日志可见）并按行推送到 Loki。

### 集成步骤（3 行改动）

```go
package main

import (
    "github.com/w910820618/loki-logger/lokitee"
    // ... 你现有的日志库 ...
)

func main() {
    // 必须在初始化日志库 *之前* 调用
    cleanup, err := lokitee.StdoutTee(lokitee.ConfigFromEnv())
    if err == nil {
        defer cleanup()
    }

    // 你原有的日志库初始化代码完全不动
    logger.Init(...)
    defer logger.Shutdown()
}
```

**关键约束**：`StdoutTee` 必须在任何持有 `os.Stdout` 引用的日志库初始化**之前**调用。否则日志库捕获的是原始 `*os.File`，pipe 拦截不到。

### lokitee 环境变量

| env | 默认 | 说明 |
|---|---|---|
| `LOKI_URL` | (空 = noop) | Loki push 端点。空字符串时 lokitee 不替换 stdout，业务零影响 |
| `LOKI_APP_NAME` | (空 = 用 SERVICE_NAME) | Loki 标签 `service` |
| `LOKI_ENV` | (空 = 用 APP_ENV，再 fallback 到 dev) | Loki 标签 `environment` |
| `LOKI_BATCH_SIZE` | 100 | 批量大小 |
| `LOKI_BATCH_WAIT` | 1s | 批量超时 |
| `LOKI_BUFFER_SIZE` | 8192 | 内部 channel 容量，满则丢日志 |

### 标签策略

lokitee 只发 3 个 Loki 标签：`service`、`environment`、`level`。
- `level` 自动从 JSON 日志的 `level` 字段提取（`error` / `warn` / `info` / `debug`）
- 非 JSON 行按 `info` 处理
- 其他所有结构化字段（`trace_id`、`request_id`、`user_id`、`caller` 等）保留在日志正文中，用 LogQL `| json` 过滤

### 与 lokitee 集成的常见错误

| 错误 | 后果 | 正确做法 |
|---|---|---|
| 在 `logger.Init()` 之后调用 `StdoutTee()` | 日志库已捕获原始 stdout，pipe 拦截不到 | 必须在所有日志库初始化前调用 |
| 忘记 `defer cleanup()` | 进程退出时缓冲区里的日志丢失，os.Stdout 可能未还原 | 始终 `defer cleanup()` |
| 设了 `LokiURL` 但没设 `AppName` 也没设 `SERVICE_NAME` | `StdoutTee` 返回 error | 至少设置其中一个 |
| 在 lokitee 之前已经有 `os.Stdout = ...` 重定向 | lokitee 拿到的"原始 stdout"是已被替换过的 | lokitee 应当是 main 中第一个动 stdout 的代码 |

---

## 七、相关文件索引

| 文件 | 作用 |
|---|---|
| `logger.go` | 唯一对外入口 `New()` |
| `config.go` | `Config` 结构体 + 默认值 + 环境变量加载 |
| `loki_core.go` | `zapcore.Core` 实现 |
| `loki_client.go` | Loki HTTP 客户端（后台 goroutine + 批量 + 重试） |
| `loki_batch.go` | 批量缓冲逻辑 |
| `label.go` | 标签策略 + 高基数黑名单 |
| `ginlog/middleware.go` | Gin HTTP 请求日志中间件（独立 sub-module） |
| `lokitee/lokitee.go` | stdout pipe 拦截器，把任意 stdout 日志旁路到 Loki |
| `lokitee/client.go` | lokitee 内部的极简 Loki HTTP push client（独立于主包，纯 stdlib） |
| `docker-compose.yaml` | 本地 Loki + Grafana 环境 |
| `CLAUDE.md` | 库内部开发指南（修改本库时阅读） |
