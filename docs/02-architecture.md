# 02 总体架构

## 1. 架构原则

1. **复用优先**：保留上游 MCP、Rancher 和 Kubernetes 客户端能力。
2. **默认安全**：只读、脱敏、白名单、审计。
3. **边界清晰**：工具层不直接处理 HTTP，HTTP 客户端不处理 MCP schema。
4. **失败可解释**：每集群返回明确状态，不用空结果掩盖错误。
5. **限额运行**：所有并发、响应大小、日志行数和执行时间均有上限。
6. **写读分离**：写操作使用独立配置和独立工具链。

## 2. 逻辑架构

```text
┌─────────────────────────────────────────────┐
│ MCP Client: Codex / Claude / Cursor         │
└──────────────────────┬──────────────────────┘
                       │ MCP tools
┌──────────────────────▼──────────────────────┐
│ mcpserver                                    │
│  - tool registration                         │
│  - schema validation                         │
│  - output serialization                      │
└──────────────────────┬──────────────────────┘
                       │ typed requests
┌──────────────────────▼──────────────────────┐
│ policy                                       │
│  - read-only / write mode                    │
│  - cluster and namespace allowlist           │
│  - confirmation token                        │
└───────────┬──────────────────────┬───────────┘
            │                      │
┌───────────▼──────────┐  ┌────────▼───────────┐
│ ops                   │  │ audit             │
│ - fan-out             │  │ - JSONL events    │
│ - cache               │  │ - redaction       │
│ - result classification│ │ - correlation ID  │
└───────────┬──────────┘  └────────────────────┘
            │
┌───────────▼─────────────────────────────────┐
│ clients                                     │
│  - rancher: Norman /v3, Steve /v1           │
│  - kubernetes: /k8s/clusters/{clusterID}/...│
└───────────┬─────────────────────────────────┘
            │ HTTPS
┌───────────▼─────────────────────────────────┐
│ Rancher control plane and managed clusters  │
└─────────────────────────────────────────────┘
```

## 3. 核心组件

### 3.1 MCP Server

职责：

- 注册工具和 JSON Schema
- 校验输入
- 将参数转换为内部请求
- 调用 Policy
- 序列化结构化结果
- 返回可操作、可解释的错误

不负责：

- 直接构造 Rancher URL
- 直接解析 Kubernetes API 响应
- 自行决定是否允许写操作

### 3.2 Rancher Client

职责：

- Basic/Bearer Token 认证
- `/v3/clusters` 集群列表
- `/v3/clusters/{id}/namespaces` 管理面查询
- Rancher 错误码和分页处理

约束：

- 共享带连接池的 `http.Client`
- 不使用 `http.DefaultClient`
- 不跟随跨域重定向并携带 Authorization
- 所有请求带 `context.Context`

### 3.3 Kubernetes Proxy Client

职责：

- 调用 `/k8s/clusters/{clusterID}/api/...`
- 调用 `/k8s/clusters/{clusterID}/apis/...`
- 列出资源、获取资源、读取日志和事件
- 处理 Kubernetes Status 错误对象

### 3.4 Multi-cluster Orchestrator

职责：

- 获取活跃集群列表
- 按并发上限分发请求
- 应用每集群超时和总超时
- 收集结果并进行稳定排序
- 将错误分类为 `found/not_found/forbidden/error/skipped`

推荐实现：

```go
g, ctx := errgroup.WithContext(parentCtx)
g.SetLimit(cfg.MaxConcurrency)

for _, cluster := range clusters {
    cluster := cluster
    g.Go(func() error {
        result := queryCluster(ctx, cluster)
        results <- result
        return nil
    })
}
```

注意：

- 单个集群失败不能取消所有其他集群，除非总上下文被取消。
- 结果汇总必须使用互斥保护或单一 collector goroutine。
- 不得无上限创建 goroutine。

### 3.5 Policy

策略检查顺序：

1. 服务是否允许该工具类别
2. 是否只读模式
3. 集群是否在白名单/黑名单
4. Namespace 是否允许
5. 写操作是否携带有效计划 ID 和确认标识
6. 是否命中禁止操作

建议权限等级：

| 等级 | 示例 | 默认 |
|---|---|---|
| `read` | list/get/log/events | 允许 |
| `plan` | 生成变更 diff | 允许 |
| `write` | patch/scale/image update | 禁止 |
| `destructive` | delete/evict/drain | 禁止 |
| `exec` | 容器命令执行 | 禁止 |

### 3.6 Audit

审计事件至少包含：

```json
{
  "timestamp": "2026-12-16T12:00:00Z",
  "request_id": "uuid",
  "actor": "token-identifier-hash",
  "tool": "ops_namespace_search",
  "operation": "read",
  "clusters": ["c-xxxxx"],
  "namespace": "aiart-release",
  "result": "success",
  "duration_ms": 421
}
```

禁止记录：

- Token Secret
- Secret 的 `data` / `stringData`
- 完整证书和密钥
- 用户密码
- 未经脱敏的完整请求 Body

## 4. Rancher API 路径

### 4.1 管理 API

```text
GET /v3/clusters?limit=-1
GET /v3/clusters/{clusterID}
GET /v3/clusters/{clusterID}/namespaces?name={namespace}
GET /v1/schemas
```

### 4.2 下游 Kubernetes API

```text
GET /k8s/clusters/{clusterID}/api/v1/namespaces/{namespace}/pods
GET /k8s/clusters/{clusterID}/apis/apps/v1/namespaces/{namespace}/deployments
GET /k8s/clusters/{clusterID}/api/v1/namespaces/{namespace}/events
GET /k8s/clusters/{clusterID}/api/v1/nodes
```

### 4.3 认证

推荐使用 Rancher API Key：

```http
Authorization: Basic base64(tokenID:tokenSecret)
```

也可以由 HTTP 客户端使用等价的 Basic Auth 配置。不得使用浏览器 Cookie。

## 5. 跨集群 Namespace 搜索流程

```text
1. 校验 namespace 名称
2. 获取集群目录（优先读缓存）
3. 过滤非 active 集群和白名单外集群
4. 并发查询每个集群
5. 对每个集群分类结果
6. 按集群名称稳定排序
7. 输出命中、未命中、无权限和错误摘要
```

结果示例：

```json
{
  "namespace": "aiart-release",
  "summary": {
    "total_clusters": 20,
    "found": 1,
    "not_found": 18,
    "forbidden": 1,
    "errors": 0,
    "duration_ms": 842
  },
  "matches": [
    {
      "cluster_id": "c-xxxxx",
      "cluster_name": "gcp-seaart-prod-us-west1",
      "status": "found",
      "project_id": "p-xxxxx"
    }
  ],
  "issues": [
    {
      "cluster_id": "c-yyyyy",
      "cluster_name": "gcp-seaart-ops-public-us-west1",
      "status": "forbidden",
      "message": "token has no namespace read permission"
    }
  ]
}
```

## 6. 写操作架构

写操作拆分两个工具：

### 6.1 `ops_change_plan`

- 读取当前资源
- 校验集群和 Namespace
- 生成目标资源和 JSON Patch
- 计算 diff 和影响范围
- 保存短时有效的计划，返回 `plan_id`

### 6.2 `ops_change_apply`

- 校验 `plan_id`
- 校验确认字符串或 confirmation token
- 再次检查资源版本，发现并发变更则拒绝执行
- 执行 Patch
- 等待并验证结果
- 记录审计

计划默认 10 分钟过期。计划内容存储在内存中，不写入用户可修改的本地文件。

## 7. 缓存

允许缓存：

- 集群目录：默认 30 秒
- API schema：默认 10 分钟
- 集群名称和 ID 映射：与集群目录相同

不允许缓存：

- Token
- Secret 内容
- Pod 日志
- 实时健康状态
- 任何写操作结果

缓存必须支持按请求绕过，例如 `fresh=true`。

## 8. 错误模型

内部统一状态：

| 状态 | 含义 |
|---|---|
| `found` | 资源存在且成功读取 |
| `not_found` | API 明确返回 404 |
| `forbidden` | API 明确返回 401/403 |
| `timeout` | 单集群或总请求超时 |
| `unavailable` | 网络、TLS、集群 Agent 离线 |
| `error` | 其他未分类错误 |
| `skipped` | 因策略、状态或选择器跳过 |

约束：

- `forbidden` 不得降级为 `not_found`
- 客户端超时不得返回空数组当作成功
- Rancher 返回 `errors` 或 `unavailable` 时必须保留原始语义摘要

## 9. 部署模式

### 本地 stdio

适用于 Codex、Claude Desktop、Cursor：

```text
Client -> spawn rancher-ops-mcp -> Rancher
```

### 团队 HTTP 模式

后续可启用 Streamable HTTP：

```text
Client -> OIDC/API Gateway -> rancher-ops-mcp -> Rancher
```

HTTP 模式必须满足：

- 仅监听可信网络
- 启用请求级 Token 或 OIDC 透传
- 禁止在服务端保存共享高权限 Token
- 配置 TLS 和审计
