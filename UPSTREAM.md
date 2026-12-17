# Upstream Baseline

本项目的定制开发基于以下上游版本。

| 项 | 值 |
|---|---|
| Repository | https://github.com/futuretea/rancher-mcp-server |
| Version | `v0.9.0` |
| Annotated tag object | `15d80e5256a691bc5af2a7041d306a8e4a57eae8` |
| Commit | `c7b0d92a42bf5a860bd03695ca419c6ee50e2212` |
| License | Apache-2.0 |
| Upstream release date | 2026-11-29 |
| Baseline recorded at | 2026-12-16 |

## License and Attribution

`rancher-ops-mcp` 是内部定制项目，不是 Rancher/SUSE 官方项目。

保留上游 Apache-2.0 `LICENSE`、版权声明和 NOTICE（如存在）。发布衍生版本时，
在 README 和 Release Notes 中明确说明：

> Customized Rancher operations MCP server, based on futuretea/rancher-mcp-server.

## Sync Procedure

1. 在独立同步分支中 fetch 上游目标 tag。
2. 记录新旧 tag 和 commit。
3. 生成 `git diff <old> <new>`，逐项评估 Rancher 客户端、MCP SDK、安全策略和依赖变化。
4. rebase 内部定制提交，禁止直接覆盖内部 `policy`、`audit` 和 `ops` 包。
5. 执行格式化、单元测试、race test 和只读集成测试。
6. 在测试 Namespace 验证 `ops_namespace_search`、日志和健康检查。
7. 更新本文档后再合并。

## Internal Change Boundaries

允许优先修改或新增：

- `internal/ops/`
- `internal/policy/`
- `internal/audit/`
- `internal/observability/`
- `skills/rancher-ops/`
- 项目文档和内部配置样例

修改上游核心文件时必须在 PR 中说明原因和未来跟进方式。

## Local Modifications to Upstream Files

当前对上游核心文件的改动保持最小：

- `pkg/core/config/config.go`：增加 `multi_cluster`、`policy`、`audit` 和
  `rancher_ca_file` 配置，设置默认只读/禁用破坏性。
- `pkg/client/norman/client.go`：支持自定义 CA，并新增带 CA 的请求级客户端构造。
- `pkg/client/steve/client.go`、`source.go`：支持自定义 CA。
- `pkg/server/mcp/mcp.go`、`resolver.go`、`capabilities.go`：注册 `ops` 工具集、
  注入策略、记录通用审计和 Prometheus 指标、将 CA 和请求级客户端传入 ops 工具。
- `pkg/server/mcp/metrics.go`：串行化 expvar 变量注册，避免并发构造 Server 时重复
  publish 导致 panic。
- `pkg/server/http/http.go`：保留 `/debug/vars`，新增 Prometheus `/metrics`。
- `pkg/toolset/client.go`：为 `CombinedClient` 挂接 Rancher ops 客户端。
- `internal/cmd/root.go`：增加 ops、审计、CA 相关 CLI 参数。
- `pkg/core/version/version.go`：内部二进制名和版本号。

这些改动只用于内部装配、TLS 和可观测性，不改变上游既有工具的默认行为。
