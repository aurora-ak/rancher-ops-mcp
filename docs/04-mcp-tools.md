# 04 MCP 工具设计

## 1. 设计原则

- 上游工具保持兼容，避免破坏已有 MCP 客户端。
- 自有工具使用 `ops_` 前缀。
- 工具输入使用 JSON Schema 明确约束。
- 所有批量工具返回稳定排序和结构化摘要。
- 所有工具都有明确的权限等级。
- 写操作与执行操作分离，不允许一个工具直接执行未预览的批量变更。

## 2. 权限等级

| 等级 | 默认 | 工具示例 |
|---|---|---|
| `read` | 允许 | `cluster_list`、`kubernetes_list`、`ops_namespace_search`、`ops_domain_route`、`ops_config_lookup` |
| `plan` | 允许 | `ops_change_plan` |
| `write` | 禁止 | `kubernetes_patch`、`ops_change_apply` |
| `destructive` | 禁止 | `kubernetes_delete` |
| `exec` | 禁止 | `kubernetes_exec` |

`read_only=true` 时，`write`、`destructive`、`exec` 必须从工具列表移除或拒绝对应调用。

## 3. 上游兼容工具

第一阶段保留上游工具：

```text
cluster_list
project_list
kubernetes_list
kubernetes_get
kubernetes_describe
kubernetes_logs
kubernetes_events
kubernetes_workload_health
kubernetes_get_all
kubernetes_top
kubernetes_watch
```

具体参数以对应上游版本为准。内部 Skill 应优先使用这些工具，而不是自行拼接 API。

## 4. 自定义工具

### 4.1 `ops_namespace_search`

在所有允许访问的活跃集群中搜索 Namespace。

输入：

```json
{
  "name": "aiart-release",
  "clusters": [],
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 12
}
```

字段：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `name` | string | 是 | Namespace 精确名称 |
| `clusters` | string[] | 否 | 空表示所有允许的活跃集群 |
| `include_inactive` | bool | 否 | 默认 false |
| `fresh` | bool | 否 | 绕过集群目录缓存 |
| `max_concurrency` | int | 否 | 1-32，受服务端上限限制 |
| `timeout_seconds` | int | 否 | 受服务端总超时上限限制 |

输出：

```json
{
  "request_id": "8e2e2d5d-2a65-4c2f-968f-23f9ff4b1cc7",
  "name": "aiart-release",
  "summary": {
    "total": 20,
    "found": 1,
    "not_found": 16,
    "forbidden": 1,
    "timeout": 1,
    "unavailable": 1,
    "error": 0,
    "skipped": 0,
    "duration_ms": 842
  },
  "matches": [
    {
      "cluster_id": "c-xxxxx",
      "cluster_name": "cluster-prod",
      "status": "found",
      "project_id": "p-xxxxx"
    }
  ],
  "issues": []
}
```

实现说明：

- Namespace 检查通过 Rancher v3 路径
  `/v3/clusters/{clusterID}/namespaces?name={name}&limit=1` 完成。
- 只请求 Rancher 返回的 cluster ID；集群名称仅用于展示和稳定排序。
- `clusters` 为空时，服务端先读取集群目录并过滤非 `active` 集群及策略禁止集群。
- `max_concurrency` 最大为 32，且不能超过服务端配置；`timeout_seconds`
  不能超过服务端 fan-out 总超时。
- `clusters` 中不存在于 Rancher 目录的 ID 返回 `not_found` issue，不会静默忽略。
- 策略拒绝、非活跃集群等未发请求的集群返回 `skipped`，并计入 summary。
- 审计事件包含 `request_id`、工具名、集群 ID、Namespace、结果和耗时。

### 4.2 `ops_workload_health`

汇总一个或多个集群中 Deployment、StatefulSet、DaemonSet 的健康状态。

输入：

```json
{
  "clusters": ["c-xxxxx"],
  "namespace": "aiart-release",
  "kinds": ["deployment", "statefulset", "daemonset"],
  "label_selector": "",
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 10
}
```

输出重点：

- `summary`：扫描集群数、工作负载总数、Healthy/Degraded/Progressing/
  ScaledToZero 计数，以及 forbidden/timeout/unavailable/error/skipped 分类。
- `workloads[]`：集群 ID/名称、Namespace、Kind、Name、ready/desired、
  updated、unavailable、ready_ratio、状态、Age 和镜像列表。
- `warnings[]`：Namespace 内最近的 Warning Event，单集群最多返回 20 条。
- `issues[]`：单个工作负载类型或 Event 查询失败时保留分类，不中断其他集群。
- `truncated=true`：工作负载或 Warning 超过 500 条时仅返回稳定排序后的前 500 条，
  summary 仍基于完整结果统计。

`kinds` 为空时默认查询三类工作负载。Namespace 必填，避免无界扫描全部 Namespace。

### 4.3 `ops_image_inventory`

跨集群汇总工作负载镜像版本。

输入：

```json
{
  "clusters": [],
  "namespace": "aiart-release",
  "workload_name": "",
  "label_selector": "",
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 10
}
```

输出：

- `images[]`：集群、Namespace、工作负载 Kind/Name、容器名称/类型、完整镜像、
  repository、tag 和 digest。
- `inconsistencies[]`：同一 Namespace、Kind、工作负载和容器在不同集群使用多个
  镜像时返回，包含各集群对应的镜像值。
- `summary`：工作负载数、镜像数、不一致数及错误分类。
- `issues[]`：权限不足、超时、不可用或部分 Kind 查询失败。
- `truncated=true`：镜像记录或不一致项超过 500 条时截断输出，summary 保持完整计数。

镜像收集覆盖 `containers`、`initContainers` 和 `ephemeralContainers`。
`workload_name` 为空时检查 Namespace 内全部 Deployment、StatefulSet 和 DaemonSet。

### 4.4 `ops_resource_summary`

对 Pod 资源 requests、limits 和可选实际使用量进行聚合。

输入：

```json
{
  "clusters": [],
  "namespace": "aiart-release",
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

输出 `items[]`，每个集群分组的字段：

- `cluster_id`、`cluster_name`、`group`
- `pod_count`
- `cpu_request_milli`、`cpu_limit_milli`
- `memory_request_bytes`、`memory_limit_bytes`
- `cpu_usage_milli`、`memory_usage_bytes`
- `metrics_available`

`include_metrics=true` 时通过 `metrics.k8s.io/v1beta1` 查询 PodMetrics；指标不可用会
作为 issue 返回，但不会丢弃 requests/limits 结果。资源计算遵循 Kubernetes
Pod 有效资源规则：普通容器求和、init 容器取最大值、再叠加 Pod overhead。

### 4.5 `ops_domain_route`

把域名或 URL 解析为 Ingress、后端 Service 和匹配的工作负载。

输入：

```json
{
  "domain": "https://moreshort.seaart.ai",
  "namespace": "",
  "clusters": [],
  "include_inactive": false,
  "fresh": false,
  "max_concurrency": 8,
  "timeout_seconds": 12
}
```

字段：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `domain` | string | 是 | 裸域名或完整 URL，自动规范化 host |
| `namespace` | string | 否 | 只扫描指定 Namespace，减少请求数 |
| `clusters` | string[] | 否 | 空表示所有允许的活跃集群 |
| `include_inactive` | bool | 否 | 默认 false |
| `fresh` | bool | 否 | 绕过集群目录缓存 |
| `max_concurrency` | int | 否 | 1-32，受服务端上限限制 |
| `timeout_seconds` | int | 否 | 受服务端总超时上限限制 |

输出重点：

- `host`、`namespace`、`summary`、`matches[]`、`issues[]`、`truncated`。
- `matches[]` 每条对应一个匹配的 Ingress 路由：集群 ID/名称、Namespace、
  Ingress 名称、IngressClass、`host_pattern`、`match_type`（`exact`/`wildcard`）、
  TLS 配置、path/pathType、后端 Service 与端口、`service_status`。
- `service`：Service 类型、ClusterIP/ExternalName、端口与 targetPort、selector。
- `workloads[]`：由 Service selector 匹配到的 Deployment、StatefulSet、
  DaemonSet，包含 ready/desired、状态、Age 和镜像。
- 匹配规则：`networking.k8s.io/v1` Ingress `spec.rules[].host` 精确匹配或单级
  通配符 `*.example.com`；空 host 兜底规则不匹配。
- 解析流程：先并发列出各集群（或允许 Namespace）的 Ingress；只对存在匹配
  Ingress 的 Namespace 查询 Service 和三类工作负载，避免无界附加请求。
- `service_status` 与 `issues[]` 保留 `found`、`not_found`、`forbidden`、
  `timeout`、`unavailable`、`error`、`skipped` 分类；后端 Service 缺失或
  无权限不会伪装成域名不存在。
- 已知集群或 Namespace 时显式传入 `clusters` / `namespace` 可进一步降低延迟。
- 不解析 Gateway API、Traefik IngressRoute 等非 Ingress 路由；无匹配且无 issue
  时只表示扫描范围内没有声明该域名的 Ingress。

### 4.6 `ops_config_lookup`

按工作负载/Service 名和配置 key 定位配置内容与来源。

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

字段：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `workload` | string | 是 | 工作负载或 Service 名称，精确匹配优先，其次部分匹配 |
| `key` | string | 是 | 配置 key 或点分路径，例如 `internalHost.searchSvc` |
| `namespace` | string | 否 | 只扫描指定 Namespace |
| `clusters` | string[] | 否 | 空表示所有允许的活跃集群 |
| `include_inactive` | bool | 否 | 默认 false |
| `fresh` | bool | 否 | 绕过集群目录缓存 |
| `include_secret_values` | bool | 否 | 返回 Secret 中的值；需要服务端 `show_sensitive_data=true`，否则返回 `***` |
| `max_concurrency` | int | 否 | 1-32，受服务端上限限制 |
| `timeout_seconds` | int | 否 | 受服务端总超时上限限制 |

匹配与解析顺序：

1. 各集群并发列出 Deployment、StatefulSet、DaemonSet（受 Namespace 白名单约束）。
2. 先按工作负载名精确匹配；没有时按 Service 名精确匹配并沿 selector 反查工作负载；
   仍没有时依次尝试工作负载部分匹配、Service 部分匹配。
3. 只对匹配到的工作负载解析配置来源：
   - 容器的 `env` 直接值或 `valueFrom.configMapKeyRef` / `secretKeyRef`；
   - 容器的 `envFrom.configMapRef` / `secretRef`（支持 `prefix`）；
   - `volumes` / `projected` 引用的 ConfigMap、Secret；
   - 上述来源都没找到时，仅在同一 Namespace 中查找名称与工作负载相关的
     ConfigMap/Secret（如 `aiart-api-config`），不跨 Namespace 全量扫描。
4. key 匹配支持：直接 key、环境变量名归一化（`internalHost.searchSvc` ↔
   `INTERNAL_HOST_SEARCH_SVC`/`INTERNALHOST_SEARCHSVC`）、以及 YAML/JSON/properties
   内容中的点分路径。

输出重点：

- `matches[]`：集群、Namespace、工作负载 Kind/Name、`name_match`
  （`workload_exact`/`workload_partial`/`service_exact`/`service_partial`）、
  `matched_service`、`sources[]`。
- `sources[]`：`source_type`（`env`/`configmap`/`secret`）、`name`、`key`、
  `container`、`env_name`、`mount_path`、`value`、`masked`、`referenced`、`matched_by`。
- `summary`：`workloads_matched`、`configmaps_checked`、`secrets_checked`、
  `values_found` 及统一错误分类计数。
- Secret 来源默认脱敏为 `***`；只有服务端 `show_sensitive_data=true` 且调用参数
  `include_secret_values=true` 时才返回值，且只返回请求的 key。
- 工作负载存在但 key 未找到时记录 `not_found` issue；权限不足、超时、不可用不会
  伪装成“配置不存在”。
- `summary.workloads_matched=0` 表示扫描范围内没有匹配的工作负载或 Service；
  未覆盖的集群见 `issues[]` 的 `forbidden`/`timeout`/`unavailable`。

### 4.7 `ops_change_plan`

生成变更计划，不执行变更。

输入：

```json
{
  "cluster_id": "c-xxxxx",
  "kind": "deployment",
  "api_version": "apps/v1",
  "namespace": "aiart-release",
  "name": "example",
  "patch": [
    {
      "op": "replace",
      "path": "/spec/replicas",
      "value": 3
    }
  ]
}
```

输出：

```json
{
  "plan_id": "plan-uuid",
  "status": "planned",
  "expires_at": "2026-12-16T12:10:00Z",
  "cluster_id": "c-xxxxx",
  "cluster_name": "cluster-prod",
  "resource_version": "123456",
  "diff": "...",
  "risk": "medium",
  "warnings": [
    "workload currently has 2 unavailable replicas"
  ],
  "patch": []
}
```

约束：

- 只支持单个 Deployment、StatefulSet 或 DaemonSet，`api_version=apps/v1`
- Patch 仅允许 `/spec/*`、`/metadata/labels/*`、`/metadata/annotations/*`
- `remove` 仅允许用于 labels/annotations
- 不允许修改 name、namespace、resourceVersion、status
- 不允许 `/spec` 整对象替换和数组 `/-` 追加
- 无变化的 Patch 会被拒绝
- diff 会过滤 managedFields/last-applied annotation，并脱敏敏感 env 值
- 计划保存在进程内存，默认 10 分钟过期

### 4.8 `ops_change_apply`

执行已确认的计划。

输入：

```json
{
  "plan_id": "plan-...",
  "confirmation": "APPLY plan-...",
  "expected_resource_version": "123456"
}
```

约束：

- 计划必须存在且未过期
- 计划必须由当前调用者生成
- 资源版本必须与计划时一致
- 确认字符串必须精确匹配
- `read_only=true` 时不注册该工具且调用会被拒绝
- 同一计划并发执行时只允许一个调用者 Claim
- 写请求不自动重试
- 执行后读取资源并验证
- 全程记录审计
- 成功后计划被删除；冲突、过期或验证失败不会自动覆盖或重试

## 5. 状态枚举

所有批量查询统一使用：

```text
found
not_found
forbidden
timeout
unavailable
error
skipped
```

禁止使用空数组表示权限不足或网络失败。

`ops_namespace_search` 的 `matches` 只包含 `found`。异常状态写入 `issues`；
普通 Namespace 未命中不逐集群输出，避免大结果集，但会计入
`summary.not_found`；调用方指定的无效 cluster ID 会作为 `not_found` issue
返回，避免静默忽略输入错误。

## 6. 输出大小限制

- 默认列表分页：100
- 最大分页：500
- 默认日志 tail：100
- 最大日志 tail：2000
- 单次输出建议不超过 256 KiB
- 超出限制时返回摘要和下一页参数

## 7. 错误响应

统一格式：

```json
{
  "status": "forbidden",
  "cluster_id": "c-xxxxx",
  "cluster_name": "cluster-prod",
  "message": "token does not have permission to read namespaces",
  "retryable": false
}
```

字段：

| 字段 | 说明 |
|---|---|
| `status` | 统一状态 |
| `cluster_id` | 相关集群 |
| `cluster_name` | 展示名称 |
| `message` | 不包含敏感信息的错误摘要 |
| `retryable` | 客户端是否可能重试 |
| `request_id` | 用于审计关联 |

## 8. 工具发现与 Skill

Skill 不应硬编码全部工具参数，而应：

1. 读取 MCP 工具列表
2. 先调用 `cluster_list`（`ops_domain_route`、`ops_config_lookup` 等内部读取集群目录的工具除外）
3. 将集群名称转换为 cluster ID
4. 优先调用语义化 `ops_*` 工具
5. 无专用工具时才组合通用 Kubernetes 工具
6. 写操作严格走 `ops_change_plan -> ops_change_apply`

当前 Skill 实现位于 `skills/rancher-ops/SKILL.md`，其中固定了只读巡检流程、
域名到服务定位、配置查询、错误语义、变更计划展示和显式确认规则。

## 9. 重试与指标

### 9.1 Rancher GET 重试

- 默认最多重试 2 次，基础退避 100ms，指数增长但不超过 2 秒，并带 jitter
- 对临时网络错误、502、503、504 重试
- 429 仅在存在可解析的 `Retry-After` 时重试
- 不重试 400/401/403/404、TLS 证书错误、写请求和已取消上下文
- 重试期间持续检查 context，总超时后立即停止

### 9.2 Prometheus 指标

HTTP 模式在 `/metrics` 暴露：

```text
rancher_ops_mcp_tool_calls_total{tool,operation,result}
rancher_ops_mcp_tool_duration_seconds{tool,operation}
rancher_ops_mcp_cluster_request_errors_total{status}
rancher_ops_mcp_policy_denials_total
rancher_ops_mcp_active_clusters
```

标签只使用工具名、操作类别、结果和状态枚举，不包含资源名、Token 或集群内容。
原有 expvar 指标继续在 `/debug/vars` 暴露。
