# 03 代码结构与代码规范

## 1. 技术栈

| 项 | 选择 |
|---|---|
| 语言 | Go |
| 上游基线 | `futuretea/rancher-mcp-server v0.9.0` |
| MCP SDK | 跟随上游，使用官方 Go MCP SDK |
| HTTP | 标准库 `net/http`，共享 `http.Client` |
| 并发 | `errgroup` + semaphore/limit |
| 日志 | `log/slog` |
| 配置 | YAML + 环境变量 |
| 测试 | 标准库 `testing`、`httptest`、race detector |
| 格式化 | `gofmt` / `gofumpt` |
| 静态检查 | `go vet`、`staticcheck`、`golangci-lint`、`govulncheck` |

开发前确认上游 `go.mod` 的最低 Go 版本。上游 README 当前声明 Go 1.26.0+，
而本机当前为 Go 1.24.4，实施 M1 前必须升级或采用预编译二进制验证方案。

## 2. 推荐目录结构

在保留上游目录的前提下，新增能力优先放到以下边界：

```text
rancher-ops-mcp/
├── cmd/
│   └── rancher-ops-mcp/
│       └── main.go
├── internal/
│   ├── app/                 # 依赖装配、生命周期
│   ├── config/              # 配置加载和校验
│   ├── mcpserver/           # MCP tool 注册和 schema
│   ├── rancher/             # Norman/Steve 客户端
│   ├── kubernetes/          # 下游 Kubernetes 代理客户端
│   ├── ops/                 # 跨集群编排和定制工具
│   ├── policy/              # 白名单、读写权限、确认
│   ├── audit/               # 审计和脱敏
│   └── observability/       # 日志、指标、request ID
├── pkg/
│   ├── version/
│   └── types/               # 仅放真正可公开复用的稳定类型
├── configs/
├── docs/
├── scripts/
├── skills/
│   └── rancher-ops/
│       └── SKILL.md
├── testdata/
├── AGENTS.md
├── Makefile
└── README.md
```

规则：

- `cmd` 只负责参数解析、依赖装配和启动。
- `internal` 不暴露为公共 API。
- `pkg` 只放确实需要外部复用的类型，禁止把业务逻辑放进去。
- `mcpserver` 不得直接调用 `http.Client`。
- `rancher` 和 `kubernetes` 不得依赖 `mcpserver`。
- `policy` 和 `audit` 不依赖具体工具实现。

## 3. 命名规范

### Go 命名

- 包名使用短小写单词，不使用下划线和驼峰。
- 导出类型使用名词，例如 `ClusterService`。
- 接口尽量小，通常 1 到 3 个方法。
- 构造函数使用 `NewXxx`。
- 错误变量命名为 `ErrXxx`。
- Context 参数统一为第一个参数，名称为 `ctx`。
- 避免 `Manager`、`Helper`、`Util` 等宽泛名称。

### MCP 工具命名

- 上游工具保持原名，例如 `cluster_list`、`kubernetes_get`。
- 自有工具统一加 `ops_` 前缀，例如：
  - `ops_namespace_search`
  - `ops_resource_summary`
  - `ops_workload_health`
  - `ops_domain_route`
  - `ops_config_lookup`
  - `ops_change_plan`
  - `ops_change_apply`

### 集群标识

- 内部字段统一使用 `cluster_id`。
- UI/展示字段使用 `cluster_name`。
- API 路径、缓存 key 和策略规则只能使用 `cluster_id`。

## 4. 函数设计

- 单函数尽量控制在 50 行以内。
- 单文件尽量控制在 500 行以内。
- 一个函数只做一件事。
- 依赖通过参数注入，禁止隐藏的包级单例。
- 复杂条件使用有名字的布尔变量或小函数。
- 公开函数必须有 GoDoc，说明超时、错误和并发语义。

示例：

```go
func (s *Service) SearchNamespace(
    ctx context.Context,
    req NamespaceSearchRequest,
) (NamespaceSearchResult, error) {
    if err := req.Validate(); err != nil {
        return NamespaceSearchResult{}, fmt.Errorf("validate namespace search: %w", err)
    }

    clusters, err := s.clusterCatalog.ActiveClusters(ctx)
    if err != nil {
        return NamespaceSearchResult{}, fmt.Errorf("list active clusters: %w", err)
    }

    return s.fanout.Search(ctx, clusters, req.Namespace), nil
}
```

## 5. 错误处理

- 使用 `%w` 包装错误。
- 使用 `errors.Is` / `errors.As` 判断错误类型。
- 禁止比较错误字符串。
- 禁止在业务代码中 `panic`；`main` 启动失败可使用明确退出码。
- 对外错误必须可操作，例如“Token 无权限”而不是“request failed”。
- 区分输入错误、权限错误、上游错误和内部错误。

推荐错误类型：

```go
type ErrorKind string

const (
    ErrorInvalidArgument ErrorKind = "invalid_argument"
    ErrorUnauthorized    ErrorKind = "unauthorized"
    ErrorForbidden       ErrorKind = "forbidden"
    ErrorNotFound        ErrorKind = "not_found"
    ErrorUnavailable     ErrorKind = "unavailable"
    ErrorTimeout         ErrorKind = "timeout"
    ErrorConflict        ErrorKind = "conflict"
)
```

## 6. Context、超时和重试

- 所有 HTTP 调用必须接收 `context.Context`。
- 每个工具调用创建总超时 context。
- 每个下游集群再派生子 context。
- 写请求不得自动重试。
- GET 请求可对网络错误、502、503、504 做有限重试。
- 429 仅在存在 `Retry-After` 时有限重试。
- 重试次数默认 2，必须带退避和 jitter。
- 用户取消或总超时后立即停止新增请求。

## 7. HTTP 客户端规范

- 全进程复用一个 `http.Client`。
- 配置连接池、TLS、超时和代理。
- 不使用 `http.DefaultClient`。
- URL 使用 `net/url` 构造，禁止字符串拼接用户输入。
- 不自动跟随跨域重定向。
- 设置 `Accept: application/json`。
- 读取响应时设置大小上限。
- 响应 Body 必须关闭，并处理 `Close` 错误。
- 敏感 Header 不进入日志。

## 8. 并发规范

- 禁止无上限 goroutine。
- 使用 `errgroup.SetLimit` 或 semaphore。
- 所有共享 map/slice 必须有锁或单一 owner。
- 每个 goroutine 必须有明确退出路径。
- 单个集群失败不能静默消失。
- 结果顺序必须稳定，不能依赖 goroutine 完成顺序。
- 运行测试时必须开启 `-race`。

## 9. JSON 与 MCP 输出

- 输入 schema 必须使用明确类型和枚举。
- 输出包含稳定字段：`status`、`cluster_id`、`cluster_name`、`message`。
- 时间使用 RFC3339。
- 时长使用毫秒整数，例如 `duration_ms`。
- 分页响应包含 `page`、`limit`、`total`。
- 默认过滤 `metadata.managedFields` 和过大的注解。
- Secret 的 `data`、`stringData` 默认替换为 `***`。
- 不返回无限长度的 Pod 日志，默认 tail 100 行并设置最大上限。

## 10. 日志规范

允许记录：

- request_id
- tool
- cluster_id
- namespace
- resource kind/name
- status
- duration
- 重试次数
- 上游 HTTP 状态码

禁止记录：

- Authorization
- Token Secret
- Secret 内容
- 密码
- 证书私钥
- 完整请求/响应 Body（写操作 diff 除外，且需脱敏）

日志使用 JSON 格式，便于采集。不得使用 `fmt.Printf` 作为业务日志。

## 11. 测试规范

### 单元测试

- 表驱动测试为主。
- 外部 HTTP 使用 `httptest.Server`。
- 不访问真实 Rancher。
- 覆盖成功、403、404、429、5xx、超时、非法 JSON。
- 缓存和去重逻辑必须测试并发安全。

### 集成测试

- 使用专用测试 Rancher 或 mock server。
- 通过 build tag 隔离，例如 `//go:build integration`。
- 集成测试不得操作生产集群。
- 写操作测试必须使用一次性 Namespace。

### 测试命令

```bash
go test ./...
go test -race ./...
go vet ./...
govulncheck ./...
```

## 12. 代码质量门禁

PR 合并前必须满足：

- `gofmt` 无差异
- `go vet` 通过
- `go test ./...` 通过
- `go test -race ./...` 通过
- `golangci-lint run` 通过
- 新增高风险逻辑有测试
- 新增 MCP 工具有 schema 和文档
- 无明文密钥

## 13. Git 和提交规范

分支：

```text
main
feature/<short-name>
fix/<short-name>
```

提交信息采用 Conventional Commits：

```text
feat(ops): add cross-cluster namespace search
fix(rancher): preserve forbidden result status
docs(architecture): describe change confirmation flow
test(kubernetes): cover downstream timeout
```

一个提交只解决一个明确问题。不要混入格式化无关文件或本地配置。

## 14. 上游同步规范

- 在 `UPSTREAM.md` 记录仓库、tag、commit 和同步日期。
- 定制代码尽量不修改上游核心文件。
- 必须修改上游文件时，在同一文件顶部或 PR 说明中标记。
- 每次上游升级执行完整单元测试和只读集成测试。
- 不允许直接覆盖内部安全策略。

## 15. 完成定义

- 文档、实现、测试三者一致
- 默认配置安全
- 错误路径可解释
- 审计事件完整
- 无凭据和敏感数据泄露
- 必要时包含回滚方案
