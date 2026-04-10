# CLAUDE.md — loki-logger AI开发指南

## 项目简介
Go 通用日志库，提供统一的 zap 日志门面，底层自动完成「控制台 + Loki」双输出。其他 Go 服务通过 `go get` 引入后一行代码初始化。技术栈：Go 1.22 + zap 1.27 + 标准库 net/http（零外部依赖推送 Loki）。

## 快速命令
```bash
# 运行全部单元测试
go test ./... -v -count=1

# 运行集成测试（需要本地 Loki）
docker compose up -d
go test ./... -tags=integration -v -count=1

# 构建检查
go build ./...

# lint
golangci-lint run
```

## 目录结构约定
```
loki-logger/
├── logger.go          # 唯一对外入口：New() 函数
├── config.go          # Config 结构体 + 默认值 + 环境变量加载
├── loki_core.go       # zapcore.Core 实现
├── loki_client.go     # Loki HTTP 客户端（后台 goroutine + 批量 + 重试）
├── loki_batch.go      # 批量缓冲逻辑（从 client 中拆出，便于测试）
├── label.go           # 标签策略 + 高基数守卫
├── logger_test.go     # 单元测试
├── integration_test.go # 集成测试（//go:build integration）
├── ginlog/            # Gin 中间件（独立 sub-module）
│   ├── go.mod         # 独立 go.mod，依赖 gin + 主模块
│   ├── middleware.go
│   └── middleware_test.go
├── docker-compose.yaml # Loki + Grafana 本地环境
├── go.mod
├── README.md
└── CLAUDE.md
```

## 开发约定

### 对外 API 设计
- 对外只暴露 3 个东西：`New(Config) (*zap.Logger, func(), error)`、`Config` 结构体、`ginlog.Middleware()`
- 内部类型全部小写不导出
- New 返回的 `func()` 是 cleanup 函数（内部调用 loki_client.Stop）

### 命名规则
- 文件名：snake_case.go
- 结构体/接口：PascalCase（导出）或 camelCase（内部）
- 常量：camelCase 或 PascalCase（按 Go 惯例）
- 测试文件：xxx_test.go 在同一 package

### 错误处理
- New() 返回 error 给调用方处理
- loki_client 内部错误只打印到 stderr（用 fmt.Fprintf(os.Stderr, ...)），绝不用 zap 记录（避免循环）
- Write() 中的 panic 必须 recover，不能传播到调用方

### 标签策略（关键！）
- 只有 app、env、level 和用户通过 LokiLabels 配置的静态标签才作为 Loki 标签
- 所有 zap Field 一律放在日志正文 JSON 中
- label.go 中维护一个高基数黑名单：user_id, request_id, trace_id, ip, order_id, session_id, token, email
- 如果用户试图通过 LokiLabels 传入黑名单 key，打印 warning 并跳过

### zapcore.Core 实现注意事项
- With() 必须返回新实例（immutable pattern），不能修改原 Core
- Write() 中编码日志用 zapcore.NewJSONEncoder，每次调用需要 clone encoder（因为 encoder 不是并发安全的）
- 推荐使用 zapcore.NewMapObjectEncoder 提取 fields，然后用 encoding/json 序列化
- Sync() 调用 loki_client.Stop()，必须阻塞直到缓冲区清空

### loki_client 实现注意事项
- channel 写入必须非阻塞：`select { case ch <- entry: default: dropCount++ }`
- HTTP 客户端设 Timeout=10s
- 响应体必须读完并丢弃：`io.Copy(io.Discard, resp.Body)` — 否则连接无法复用
- 指数退避：500ms * 2^(attempt-1)，最多 MaxRetries 次

### 测试规范
- 单元测试用 httptest.NewServer 模拟 Loki
- 集成测试用 `//go:build integration` 标记
- 测试 channel 背压时用容量很小的 channel + 阻塞的 mock server
- 遵循已有的 TDD 技能：obra/superpowers（RED-GREEN-REFACTOR）

## 关键架构决策
1. **自建轻量客户端而非 grafana/loki-client-go** — 避免 30+ 间接依赖，JSON POST 对我们的量级够用
2. **zapcore.Core 而非 zap.Sink** — Core 能拿到结构化字段，精确控制标签 vs 正文
3. **Gin middleware 独立 sub-module** — 不用 Gin 的项目不会被拖入 gin 依赖
4. **纯 JSON 不用 Protobuf** — 减少 snappy/protobuf 依赖，日志量 < 1MB/s 无性能差异
5. **非阻塞 channel 写入** — 宁可丢日志也不阻塞业务

## 常见陷阱
1. ❌ 把 user_id、order_id 等高基数字段作为 Loki 标签 → Loki 内存爆炸
2. ❌ loki_client 内部用 zap 记录错误 → 死循环
3. ❌ zapcore.Core.With() 修改原实例 → 并发 bug
4. ❌ 忘记读取 HTTP response body → TCP 连接泄露
5. ❌ Loki 时间戳用 int 而非 string → Loki 返回 400

## 当前进度
- [ ] 项目初始化（go.mod + 目录）
- [ ] config 模块
- [ ] label 模块
- [ ] loki_client 模块
- [ ] loki_core 模块
- [ ] logger 入口
- [ ] ginlog middleware
- [ ] 单元测试全通过
- [ ] 集成测试
- [ ] README.md
