# rancher-ops-mcp

面向 Rancher 多集群运维的 MCP Server。项目基于
`futuretea/rancher-mcp-server v0.9.0`（commit
`c7b0d92a42bf5a860bd03695ca419c6ee50e2212`）做内部定制。

> 当前版本：`v0.4.0`。已实现跨集群只读巡检、资源汇总、策略与审计、统一 CA、
> GET 重试、Prometheus 指标、变更计划/受控应用和 `rancher-ops` Skill。
> 默认仍为只读模式，`ops_change_apply` 在 `read_only=true` 时不会注册。

## 已实现能力

- 保留上游 `rancher`、`kubernetes` 工具集，包括 `cluster_list`、
  `kubernetes_list`、日志、事件、健康汇总等。
- 新增 `ops_namespace_search`：在允许的活跃集群中并发搜索精确 Namespace。
- 新增 `ops_workload_health`：跨集群汇总 Deployment、StatefulSet、DaemonSet
  健康状态和 Namespace Warning Event。
- 新增 `ops_image_inventory`：跨集群汇总容器镜像，并检测同名工作负载的镜像漂移。
- 新增 `ops_resource_summary`：聚合 Pod requests、limits 和可选 metrics-server 用量。
- 新增 `ops_domain_route`：一次并发调用将域名/URL 解析为 Ingress、Service 和
  匹配的工作负载，避免逐集群、逐 Namespace 手工排查。
- 新增 `ops_config_lookup`：按工作负载/Service 名和配置 key 一次定位 env、
  ConfigMap、Secret 的配置值与来源，避免全量扫描 ConfigMap/Secret。
- 新增 `ops_change_plan`：生成单资源 JSON Patch、diff、风险和短期内存计划。
- 新增 `ops_change_apply`：仅在 `read_only=false` 时注册，要求精确确认和
  `resourceVersion` 校验，写后自动回读验证。
- 多集群请求具备并发上限、单集群超时、总超时和取消传播。
- 统一区分 `found`、`not_found`、`forbidden`、`timeout`、`unavailable`、
  `error`、`skipped`，禁止把 403 或超时报告为“不存在”。
- 支持集群允许/拒绝列表和 Namespace 白名单；策略拒绝发生在 HTTP 请求前。
- 默认只读、默认禁用破坏性操作、默认屏蔽 Secret。
- 所有 MCP 工具调用写入 JSONL 审计；审计只保存 Token 哈希，不保存 Token 明文。
- 集群目录按客户端实例缓存，避免跨调用者的 Token 数据串用。
- 企业内网 CA 统一应用于 Norman、Steve 和 ops Rancher 客户端。
- Rancher GET 请求对临时网络错误、502/503/504 做有限退避重试；429 仅在有
  `Retry-After` 时重试。
- HTTP 模式暴露 Prometheus 文本指标 `/metrics`；原有 expvar 保留在 `/debug/vars`。
- 提供 [skills/rancher-ops/SKILL.md](skills/rancher-ops/SKILL.md) Agent 运维流程。

## 快速开始

要求 Go `1.26.0+`。`go.mod` 会自动使用声明的 Go 工具链。

```bash
cp .env.example .env
# 编辑 .env，或通过 Keychain/1Password/Vault 注入，不要把凭据提交到仓库
set -a
. ./.env
set +a

make build
./bin/rancher-ops-mcp --config configs/config.example.yaml version
```

不要在生产环境使用 `rancher_tls_insecure: true`。内部 CA 通过
`rancher_ca_file` 或 `RANCHER_MCP_RANCHER_CA_FILE` 配置，并同时应用于
Rancher Norman、Steve 和新增 ops 客户端。该参数不能与
`rancher_tls_insecure` 同时设置。

### MCP 客户端配置

stdio 模式示例：

```json
{
  "mcpServers": {
    "rancher-ops": {
      "command": "/absolute/path/to/rancher-ops-mcp/bin/rancher-ops-mcp",
      "args": [
        "--config",
        "/absolute/path/to/rancher-ops-mcp/configs/config.example.yaml"
      ],
      "env": {
        "RANCHER_MCP_RANCHER_SERVER_URL": "https://rancher.example.com",
        "RANCHER_MCP_RANCHER_TOKEN": "token-id:token-secret",
        "RANCHER_MCP_RANCHER_CA_FILE": "/absolute/path/to/company-ca.pem"
      }
    }
  }
}
```

环境变量优先级高于配置文件；命令行参数优先级最高。

### Docker Compose（HTTP 模式）

Docker Compose 默认启动 HTTP MCP 服务，监听本机
`http://127.0.0.1:8080`，不会向外网暴露端口。

```bash
cp .env.docker.example .env
# 编辑 .env，填入 Rancher URL 和 Token

docker compose up -d --build
docker compose ps
```

验证服务：

```bash
curl http://127.0.0.1:8080/healthz
curl http://127.0.0.1:8080/metrics
```

MCP HTTP 入口：

```text
http://127.0.0.1:8080/mcp
```

如果 MCP 客户端支持 Streamable HTTP，直接配置该 URL；如果客户端只支持
stdio，请使用前面的本地二进制配置。

查看日志和审计：

```bash
docker compose logs -f
docker compose exec rancher-ops-mcp cat /app/logs/audit.jsonl
docker compose cp rancher-ops-mcp:/app/logs/audit.jsonl ./audit.jsonl
```

停止服务：

```bash
docker compose down
```

如需使用内部 CA：

```bash
mkdir -p certs
cp /path/to/company-ca.pem certs/company-ca.pem
```

然后：

1. 在 `docker-compose.yml` 中取消 CA volume 注释；
2. 在 `.env` 中设置 `RANCHER_MCP_RANCHER_CA_FILE=/etc/rancher-ops/ca.pem`；
3. 重新执行 `docker compose up -d --build`。

默认 `read_only=true`，Compose 启动的工具列表不会包含 `ops_change_apply`。
只有在隔离的测试环境才考虑在 `.env` 中设置 `RANCHER_MCP_READ_ONLY=false`。

## `ops_namespace_search`

输入：

```json
{
  "name": "xxxx",
  "clusters": [],
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 12
}
```

`clusters` 为空时搜索所有允许的活跃集群。`max_concurrency` 和
`timeout_seconds` 会被服务端配置上限收敛。输出包含：

- `request_id`
- `summary`：各状态计数和总耗时
- `matches`：命中的集群 ID、名称和项目 ID
- `issues`：`forbidden`、`timeout`、`unavailable`、`error`、`skipped` 等异常

## `ops_workload_health`

输入：

```json
{
  "namespace": "xxxx",
  "clusters": [],
  "kinds": ["deployment", "statefulset", "daemonset"],
  "label_selector": "",
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 10
}
```

输出包括每个工作负载的 `ready/desired`、不可用副本、更新进度、健康状态、
镜像列表，以及 Namespace 内最近的 Warning Event。单个 Kind 查询失败会进入
`issues`，不会丢弃其他集群或 Kind 的成功结果。

## `ops_image_inventory`

输入：

```json
{
  "namespace": "xxxx",
  "clusters": [],
  "workload_name": "",
  "label_selector": "",
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 10
}
```

输出每个容器的完整镜像、repository、tag、digest，并将同一 Namespace、
Kind、工作负载和容器在不同集群使用多个镜像的情况列入
`inconsistencies`。覆盖普通容器、初始化容器和临时容器。

## `ops_resource_summary`

输入：

```json
{
  "namespace": "xxxx",
  "clusters": [],
  "group_by": "namespace",
  "group_by_key": "",
  "label_selector": "",
  "include_metrics": false,
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 10
}
```

输出每个集群分组的 Pod 数、CPU/Memory requests 和 limits。设置
`include_metrics=true` 且集群存在 metrics-server 时，额外返回实际 CPU/Memory
用量；metrics 不可用时会记录分类 issue，不丢弃 requests/limits 汇总。

## `ops_domain_route`

把一个域名或 URL 一次性解析为 Ingress、后端 Service 和实际承载的工作负载。
适合“这个域名对应哪个服务 / 是否需要改我的服务”这类定位问题，不需要先
`cluster_list` 再逐集群、逐 Namespace 查 Ingress 和 Service。

输入：

```json
{
  "domain": "https://xxx.xxx.xxx",
  "namespace": "",
  "clusters": [],
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 12
}
```

- `domain` 支持裸域名或完整 URL，自动去 scheme、端口、路径并转小写。
- `namespace`、`clusters` 可选；已知时传入可进一步减少请求数。
- 匹配 `networking.k8s.io/v1` Ingress 的精确 host 及单级通配符
  `*.example.com`；空 host 的兜底规则不会误匹配。
- 只对存在匹配 Ingress 的集群继续查询 Service 和 Deployment、StatefulSet、
  DaemonSet，因此默认全集群扫描通常 1-3 秒内返回，最终耗时受
  `max_concurrency`、单集群超时和 `fanout_timeout` 约束。

输出中的每条 `matches[]` 包含：

- 集群 ID / 名称、Namespace、Ingress 名称、IngressClass、命中的 host/pattern、
  TLS 与 TLS Secret 名称。
- Ingress 路径、后端 Service 名称和端口；`service` 包含 Service 类型、
  ClusterIP、端口、targetPort 和 selector。
- `workloads[]`：由 Service selector 匹配到的 Deployment、StatefulSet、
  DaemonSet，包含 ready/desired、状态、Age 和镜像。
- `service_status` 与 `issues[]`：区分 `found`、`not_found`、`forbidden`、
  `timeout`、`unavailable`、`error`、`skipped`，403/超时不会伪装成不存在。

没有匹配且没有 issues 时，只表示扫描范围内没有声明该域名的
`networking.k8s.io/v1` Ingress；外部负载均衡、Gateway API、Traefik
`IngressRoute` 等非 Ingress 路由不在本次解析范围内。

## `ops_config_lookup`

按“工作负载/Service 名 + 配置 key”一次定位配置内容和来源，面向
“帮我查一下集群中 aiart-api 服务的 internalHost.searchSvc 配置内容是啥”
这类自然语言问题，无需遍历所有 ConfigMap/Secret，也无需使用
`kubernetes_get_all`。

输入：

```json
{
  "workload": "aiart-api",
  "key": "internalHost.searchSvc",
  "namespace": "",
  "clusters": [],
  "include_inactive": false,
  "fresh": false,
  "include_secret_values": false,
  "max_concurrency": 8,
  "timeout_seconds": 12
}
```

解析能力：

- 先按工作负载名匹配 Deployment / StatefulSet / DaemonSet（精确优先，其次部分匹配）；
  没有同名工作负载时，按 Service 名匹配 selector 再反查工作负载。
- 检查普通容器、init 容器和临时容器的 `env`、`envFrom`、`configMapKeyRef` /
  `secretKeyRef`，以及 `volumes` / `projected` 挂载的 ConfigMap 和 Secret。
- 支持直接 key 匹配、环境变量名归一化匹配（如 `internalHost.searchSvc` 对应
  `INTERNAL_HOST_SEARCH_SVC` / `INTERNALHOST_SEARCHSVC`）、以及 YAML/JSON/
  properties 配置文件中的点分路径（如 `internalHost.searchSvc`）。
- 如果显式引用的来源里没有找到，再只扫描同一 Namespace 中名称与工作负载相关
  （如 `aiart-api-config`）的 ConfigMap/Secret，不跨 Namespace 全量扫描。
- 输出 `matches[].sources[]`：来源类型（`env` / `configmap` / `secret`）、对象名、
  key、容器名、环境变量名、挂载路径、是否被工作负载显式引用、匹配方式与值。
- Secret 来源默认返回脱敏值 `***` 并标记 `masked=true`；需要返回值时，服务端需设置
  `show_sensitive_data: true` 且调用时传 `include_secret_values: true`。工具只返回
  请求的那个 key，不会输出 Secret 的其他数据。
- 错误语义与其它 `ops_*` 工具一致，`forbidden`、`timeout`、`unavailable` 单独分类；
  工作负载存在但 key 未找到时返回 `not_found` issue，不会静默返回空结果。
- `summary.workloads_matched=0` 表示扫描范围内没有匹配到工作负载/Service，未覆盖的
  集群需查看 `issues[]`，不能直接当作“配置不存在”。

## 变更计划与受控应用

`ops_change_plan` 始终是只读预览，不修改集群。它只接受单个 Deployment、
StatefulSet 或 DaemonSet 的窄范围 RFC 6902 Patch：

- 允许修改 `/spec/*`、`/metadata/labels/*` 和 `/metadata/annotations/*`
- 禁止修改资源名称、Namespace、`resourceVersion`、`status`
- `remove` 仅允许用于 labels/annotations
- 返回统一 diff、风险等级、警告、`resource_version`、`plan_id` 和过期时间

`ops_change_apply` 仅在 `read_only=false` 时注册。执行前必须精确提供：

```json
{
  "plan_id": "plan-...",
  "confirmation": "APPLY plan-...",
  "expected_resource_version": "123456"
}
```

服务端还会校验计划所有者、过期时间、原始资源哈希和当前 `resourceVersion`，
执行后重新读取资源并验证每一条 Patch 意图。写操作不会自动重试。

## 配置

完整样例见 [configs/config.example.yaml](configs/config.example.yaml) 和
[.env.example](.env.example)。

关键默认值：

| 配置 | 默认值 |
|---|---|
| `read_only` | `true` |
| `disable_destructive` | `true` |
| `multi_cluster.max_concurrency` | `8` |
| `multi_cluster.per_cluster_timeout` | `5s` |
| `multi_cluster.fanout_timeout` | `12s` |
| `multi_cluster.cluster_cache_ttl` | `30s` |
| `policy.plan_ttl` | `10m` |
| `audit.enabled` | `true` |

## 安全约束

- 只使用 Rancher API Token 或 Access Key，不使用浏览器 Cookie。
- MCP 路径只使用 Rancher 返回的 cluster ID，不使用显示名称。
- 不在命令行、URL、日志、审计和 MCP 返回内容中写入真实凭据。
- Secret 的 `data`/`stringData` 默认脱敏。
- 写操作默认关闭；只有显式设置 `read_only=false` 才注册 `ops_change_apply`。
- `disable_destructive=true` 默认开启，删除、驱逐、drain、exec 不在 ops 写路径中。

## 开发与验证

```bash
make fmt
make vet
make test
make race
make check
```

提交前必须通过 `gofmt`、`go vet`、`go test ./...` 和
`go test -race ./...`。测试全部使用 `httptest` 或本地 fake，不连接真实 Rancher。

HTTP 模式指标：

```text
GET /metrics       # Prometheus text exposition
GET /debug/vars    # 上游 expvar JSON
GET /healthz       # 服务能力健康状态
```

## 文档

| 文档 | 内容 |
|---|---|
| [01-project-plan.md](docs/01-project-plan.md) | 背景、范围、需求与版本规划 |
| [02-architecture.md](docs/02-architecture.md) | 架构、组件边界、错误模型与安全设计 |
| [03-code-standards.md](docs/03-code-standards.md) | 代码、测试和提交规范 |
| [04-mcp-tools.md](docs/04-mcp-tools.md) | MCP 工具契约 |
| [05-implementation-plan.md](docs/05-implementation-plan.md) | 分阶段实施计划与当前进度 |
| [06-testing-and-operations.md](docs/06-testing-and-operations.md) | 测试、发布与运维规范 |
| [07-docker-compose-guide.md](docs/07-docker-compose-guide.md) | Docker Compose 本地启动与使用指南 |
| [UPSTREAM.md](UPSTREAM.md) | 上游版本、许可证与同步流程 |
