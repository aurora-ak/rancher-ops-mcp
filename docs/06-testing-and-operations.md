# 06 测试、发布与运维规范

## 1. 测试分层

```text
Unit tests
  ├─ config validation
  ├─ policy decisions
  ├─ error classification
  ├─ URL construction
  ├─ redaction
  └─ cache and fan-out

Integration tests
  ├─ mock Rancher + Kubernetes proxy
  ├─ MCP request/response contract
  └─ timeout and partial failure

Manual acceptance
  ├─ read-only Rancher environment
  ├─ one disposable cluster and namespace
  └─ production read-only smoke tests
```

## 2. 必测场景

| 场景 | 预期 |
|---|---|
| 集群列表 200 | 正确解析 name/id/state |
| Namespace 存在 | `found` |
| Namespace 明确 404 | `not_found` |
| Namespace 读取 403 | `forbidden` |
| Token 无效 401 | 全局认证错误 |
| 单集群超时 | 该集群 `timeout`，其他集群继续 |
| 总超时 | 返回已完成和未完成摘要 |
| Agent 离线 | `unavailable` |
| API 返回非 JSON | `error`，保留状态码摘要 |
| Secret 查询 | 默认 `***` |
| 白名单外集群 | `skipped` 或 `forbidden`，不发请求 |
| 写操作只读模式 | 拒绝 |
| 计划过期 | 拒绝 |
| resourceVersion 冲突 | 拒绝并提示刷新 |
| 批量输出过大 | 分页或摘要 |

## 3. Mock 测试数据

测试数据放 `testdata/`，不包含真实 Token、集群证书和生产资源内容。

建议目录：

```text
testdata/
├── rancher/
│   ├── clusters.json
│   ├── namespaces-found.json
│   ├── namespaces-empty.json
│   └── forbidden.json
└── kubernetes/
    ├── deployments.json
    ├── pods.json
    └── events.json
```

## 4. MCP 契约测试

每个工具至少验证：

1. 工具出现且 schema 可解析。
2. 必填字段缺失时返回输入错误。
3. 权限不足时不调用上游。
4. 成功结果结构稳定。
5. 错误结果不会伪装成成功。
6. 输出不包含敏感字段。

## 5. 当前 Rancher 的只读验收

测试目标：

- 已知 Namespace：`aiart-release`
- 已知命中集群 ID：`c-m2qcn`
- 已知命中显示名称：`gcp-seaart-prod-us-west1`

验收步骤：

1. 调用 `cluster_list`，确认能看到 `c-m2qcn`。
2. 调用 `ops_namespace_search(name="aiart-release")`。
3. 确认 matches 包含 `c-m2qcn`。
4. 确认其他可访问集群不会误报命中。
5. 对权限受限集群，status 必须是 `forbidden` 或 `unavailable`，不能是 `not_found`。
6. 检查日志中无 Token 和完整证书。

该验收只证明 API 和工具链路正确，不代表账号对全部集群拥有完整 Namespace 权限。

### 本地自动测试

```bash
make fmt
make vet
make test
make race
```

新增的 `ops_namespace_search` 测试覆盖：

- 有界并发和单集群/总超时；
- `found`、`not_found`、`forbidden`、`timeout` 的部分失败聚合；
- 集群/Namespace 白名单在发请求前拒绝；
- 非活跃集群跳过；
- Rancher 401/403/404/429/5xx、非法 JSON 和超大响应；
- 审计 JSONL 不包含 Token；
- MCP 工具 schema、注册条件和端到端调用。

新增的 `ops_workload_health` 和 `ops_image_inventory` 测试覆盖：

- 跨集群健康状态、Warning Event 和稳定排序；
- 部分 Kind 403 时保留其他健康结果；
- 策略/非活跃集群在请求前跳过；
- 镜像 repository/tag/digest 解析；
- 跨集群同名工作负载镜像漂移识别；
- 使用自签 CA 的 Rancher、Norman、Steve 和 ops 客户端端到端调用。

新增的 `ops_resource_summary`、重试、指标和变更测试覆盖：

- Pod 普通容器求和、init 容器取最大值、Pod overhead；
- metrics-server 可用与不可用时的降级；
- Rancher 503 退避重试、429 + `Retry-After`、无 `Retry-After` 不重试和取消传播；
- Prometheus 文本指标和 histogram bucket；
- 变更 Patch 范围校验、敏感 env 脱敏、无变化拒绝；
- 计划过期、调用者不一致、确认字符串错误、`resourceVersion` 冲突；
- `read_only=true` 时不注册 `ops_change_apply`；
- MCP 端到端 `ops_change_plan -> ops_change_apply` 写后验证。

新增的 `ops_domain_route` 测试覆盖：

- 域名/URL 规范化、精确 host 和单级 wildcard host 匹配；
- Ingress -> Service -> Deployment/StatefulSet/DaemonSet 的 selector 关联；
- 多集群并发上限、部分集群 403/超时/不可用分类；
- Namespace 白名单在请求前生效，未授权 Namespace 不被扫描或返回；
- 后端 Service 缺失、Service 查询 403、单个工作负载 Kind 403 的降级；
- 超过 500 条匹配时的稳定截断；
- MCP 端到端调用、审计记录和 Token 不泄露。

新增的 `ops_config_lookup` 测试覆盖：

- 工作负载名精确/部分匹配、Service selector 反查工作负载；
- 容器 env、`envFrom`、`configMapKeyRef`/`secretKeyRef`、挂载 ConfigMap/Secret；
- YAML/JSON/properties 内容中的 `internalHost.searchSvc` 点分路径解析；
- 同 Namespace 命名约定对象的兜底查找，不跨 Namespace 全量扫描；
- Secret base64 解码与默认脱敏、`show_sensitive_data` + `include_secret_values` 放行；
- 多集群并发上限、403/超时/不可用/跳过分类和 Namespace 白名单；
- key 未找到时的 `not_found` 语义；
- MCP 端到端调用、审计记录和 Token 不泄露。

## 6. CI 流水线

推荐步骤：

```text
1. checkout
2. install Go
3. gofmt check
4. go vet
5. golangci-lint
6. go test ./...
7. go test -race ./...
8. govulncheck
9. build linux/amd64 and darwin/arm64
10. generate checksums
```

写操作集成测试只在受控测试环境运行，使用独立 job 和人工批准。

## 7. 发布规范

### 版本号

使用语义化版本：

```text
v0.1.0  baseline
v0.2.0  namespace search
v0.3.0  policy + audit
v0.4.0  write plan/apply
v1.0.0  internal stable
```

### 发布产物

- `rancher-ops-mcp-darwin-arm64`
- `rancher-ops-mcp-darwin-amd64`
- `rancher-ops-mcp-linux-amd64`
- `rancher-ops-mcp-linux-arm64`
- `checksums.txt`
- `README.md`
- `config.example.yaml`
- Skill 包

### 发布前检查

- 版本号和 tag 一致
- 上游版本记录正确
- 无 `.env` 和 Token
- 只读 smoke test 通过
- 回滚文档存在

## 8. 运行配置分层

建议至少维护三套配置：

| Profile | 权限 | 用途 |
|---|---|---|
| `readonly` | 只读 | Codex 日常查询、巡检 |
| `change-plan` | 只读 + 计划 | 变更前 diff 和风险评估 |
| `write-test` | 写权限 | 仅测试环境，人工批准 |

生产写权限不应默认加载到通用 Agent 会话中。

### Docker Compose 本地运行

仓库根目录提供 `docker-compose.yml` 和 `.env.docker.example`：

完整启动、客户端接入、自然语言操作、变更确认和故障排查见
[07-docker-compose-guide.md](07-docker-compose-guide.md)。

```bash
cp .env.docker.example .env
docker compose up -d --build
docker compose ps
```

Compose 默认：

- HTTP/Streamable MCP 监听 `127.0.0.1:8080`
- MCP 入口 `/mcp`，健康检查 `/healthz`，指标 `/metrics`
- 配置文件只读挂载为 `/app/config.yaml`
- 审计日志写入命名卷 `rancher-ops-logs` 的 `/app/logs/audit.jsonl`
- 以非 root 用户运行
- 通过二进制 `healthcheck` 子命令检查 `/healthz`

容器构建需要从 Docker Hub 拉取 `golang:1.26-alpine` 和
`cgr.dev/chainguard/wolfi-base`。如果本机访问镜像仓库受限，需要先配置
Docker 镜像代理/镜像源。

## 9. 监控指标

至少监控：

- 工具调用次数和错误率
- 每工具 P50/P95/P99 延迟
- 上游 401/403/429/5xx 数量
- 单集群超时数量
- 策略拒绝数量
- 活跃集群数
- 写操作数量和结果

HTTP 模式下 Prometheus 指标通过 `/metrics` 暴露，上游 expvar 保留在
`/debug/vars`。标签不包含资源名、cluster ID、Token 或日志内容。

敏感维度不能作为 Prometheus label，例如资源名称、Token ID 或日志内容。

## 10. 故障处理

### 401 Unauthorized

- 检查 Token 是否过期
- 检查 Token 格式
- 检查 Rancher URL
- 不自动重试

### 403 Forbidden

- 检查 Rancher RBAC
- 检查 Namespace/项目权限
- 结果标记 `forbidden`，不要重试

### TLS 错误

- 配置正确 CA
- 检查证书链
- 开发环境才使用 insecure
- 不要通过全局关闭 TLS 校验绕过

### 集群超时

- 检查 Rancher cluster agent 连接状态
- 降低并发
- 检查下游 API 负载
- 对单集群标记 `timeout`，批量任务继续

### 结果过多

- 添加 namespace、label selector 或 kind 过滤
- 降低 limit
- 使用摘要工具
- 分批执行

## 11. 回滚

发布回滚：

1. 切回上一个 stable 二进制。
2. 恢复上一版配置。
3. 确认只读模式。
4. 验证 `cluster_list` 和一次 Namespace 查询。
5. 分析审计日志和新版本指标。

写操作回滚必须依赖预先保存的资源 diff 和原资源快照，不允许假设可自动恢复。

## 12. Agent 使用规范

- 自然语言中的集群名称先解析为集群 ID。
- 每次批量操作先说明影响范围。
- 写操作必须先返回计划，不直接执行。
- 删除、驱逐、drain、exec 必须人工确认。
- 结果中明确列出 `forbidden`、`timeout` 和 `unavailable`。
- 不将生产 Secret 发送到外部模型或第三方服务。
