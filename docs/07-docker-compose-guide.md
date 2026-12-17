# Docker Compose 本地运行与使用指南

本文说明如何使用 Docker Compose 在本机运行 `rancher-ops-mcp`，以及如何通过
MCP 客户端使用自然语言进行只读巡检和受控变更。

## 1. 适用范围

Docker Compose 默认运行 **HTTP/Streamable HTTP 模式**：

- 监听地址：`127.0.0.1:8080`
- MCP 入口：`http://127.0.0.1:8080/mcp`
- SSE 入口：`http://127.0.0.1:8080/sse`
- 健康检查：`http://127.0.0.1:8080/healthz`
- Prometheus 指标：`http://127.0.0.1:8080/metrics`
- 上游 expvar：`http://127.0.0.1:8080/debug/vars`

默认只绑定本机回环地址，不对外网开放。当前静态 Token 模式的 HTTP 服务没有额外
HTTP 鉴权，不应把端口直接暴露到公网或不可信网络。

## 2. 前置条件

- 本机已安装 Docker 和 Docker Compose v2
- 能访问 Rancher Server
- 已准备 Rancher API Token，不要使用浏览器 Cookie
- 如果 Rancher 使用内部 CA 或自签证书，需要准备对应的 CA 公钥 PEM
- 首次构建需要能拉取 `golang:1.26.0-alpine` 和
  `cgr.dev/chainguard/wolfi-base`；访问 Docker 镜像仓库受限时先配置 Docker
  代理或镜像源

## 3. 准备环境变量

进入项目根目录：

```bash
cd /Users/mac054/Desktop/xinghe/devops/xiaoli-ops/rancher-ops-mcp
```

首次使用复制 Docker 环境变量模板：

```bash
cp .env.docker.example .env
chmod 600 .env
```

如果已有 `.env`，不要覆盖，按模板补充缺少的变量。

最小配置示例：

```dotenv
RANCHER_MCP_RANCHER_SERVER_URL=https://rancher.example.com
RANCHER_MCP_RANCHER_TOKEN=token-id:token-secret
RANCHER_MCP_READ_ONLY=true
```

常用配置：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `RANCHER_MCP_RANCHER_SERVER_URL` | 必填 | Rancher Server HTTPS 地址 |
| `RANCHER_MCP_RANCHER_TOKEN` | 必填 | Rancher API Token，格式通常为 `token-id:token-secret` |
| `RANCHER_MCP_RANCHER_CA_FILE` | 空 | 容器内 CA 文件路径，例如 `/etc/rancher-ops/ca.pem` |
| `RANCHER_MCP_RANCHER_TLS_INSECURE` | `false` | 仅开发环境使用，生产保持 `false` |
| `RANCHER_MCP_READ_ONLY` | `true` | 只读模式；为 `true` 时不注册 `ops_change_apply` |
| `RANCHER_MCP_DISABLE_DESTRUCTIVE` | `true` | 禁用破坏性操作 |
| `RANCHER_MCP_SHOW_SENSITIVE_DATA` | `false` | 是否允许显示 Secret 等敏感内容 |
| `RANCHER_MCP_TOOLSETS` | `rancher,kubernetes,ops` | 启用的工具集 |
| `RANCHER_OPS_MAX_CLUSTER_CONCURRENCY` | `8` | 多集群最大并发数，范围 1-32 |
| `RANCHER_OPS_PER_CLUSTER_TIMEOUT` | `5s` | 单集群请求超时 |
| `RANCHER_OPS_FANOUT_TIMEOUT` | `12s` | 单次 fan-out 总超时 |
| `RANCHER_OPS_CLUSTER_CACHE_TTL` | `30s` | 集群目录缓存时间 |
| `RANCHER_OPS_PLAN_TTL` | `10m` | 变更计划有效期 |
| `RANCHER_OPS_ALLOWED_CLUSTERS` | 空 | 允许的 cluster ID，逗号分隔 |
| `RANCHER_OPS_DENIED_CLUSTERS` | 空 | 拒绝的 cluster ID，优先级高于允许列表 |
| `RANCHER_MCP_AUDIT_ENABLED` | `true` | 是否写入 JSONL 审计日志 |

审计路径由 Compose 固定为容器内 `/app/logs/audit.jsonl`，并持久化到命名卷
`rancher-ops-logs`。

## 4. 内部 CA 配置

如果 Rancher 使用公司内部 CA 或自签证书，按以下步骤配置：

```bash
mkdir -p certs
cp /path/to/company-ca.pem certs/company-ca.pem
```

确认证书是 PEM 公钥证书，而不是私钥：

```bash
openssl x509 -in certs/company-ca.pem -noout -subject -issuer -dates
```

编辑 `docker-compose.yml`，取消 CA volume 注释：

```yaml
- ./certs/company-ca.pem:/etc/rancher-ops/ca.pem:ro
```

在 `.env` 中设置容器内路径：

```dotenv
RANCHER_MCP_RANCHER_CA_FILE=/etc/rancher-ops/ca.pem
```

注意：

- 不能填写宿主机路径，例如 `/Users/.../company-ca.pem`；
- 不要同时设置 `RANCHER_MCP_RANCHER_TLS_INSECURE=true`；
- CA 文件是公钥证书，可以包含根 CA 和必要的中间证书；
- 不要提交真实 `.env`、Token、私钥或生产日志。

如果 Rancher 使用 Let's Encrypt 等公网可信证书，保持
`RANCHER_MCP_RANCHER_CA_FILE=` 为空即可。

## 5. 启动服务

```bash
docker compose up -d --build
```

查看容器状态：

```bash
docker compose ps
```

查看启动日志：

```bash
docker compose logs -f
```

预期能够看到 MCP 启动、工具注册和健康状态日志。默认只读模式下工具列表不包含
`ops_change_apply`。

## 6. 验证部署

### 6.1 检查健康接口

```bash
curl -sS http://127.0.0.1:8080/healthz
```

重点检查：

```json
{
  "status": "ok",
  "capabilities": {
    "rancher": {
      "configured": true,
      "available": true
    },
    "kubernetes": {
      "configured": true,
      "available": true
    }
  }
}
```

`status=ok` 只表示 MCP 进程存活；必须同时确认
`capabilities.rancher.available=true`，才说明 Rancher URL、Token、CA 和网络链路
可用。

### 6.2 检查 Prometheus 指标

```bash
curl -sS http://127.0.0.1:8080/metrics | head
```

### 6.3 检查容器内部健康检查

```bash
docker compose exec rancher-ops-mcp \
  /usr/local/bin/rancher-ops-mcp healthcheck \
  --url http://127.0.0.1:8080/healthz
```

该命令只检查 HTTP 健康端点，不替代 Rancher 能力检查。

## 7. 接入 MCP 客户端

在支持 Streamable HTTP 的 MCP 客户端中填写：

```text
http://127.0.0.1:8080/mcp
```

常见配置结构示例：

```json
{
  "mcpServers": {
    "rancher-ops": {
      "type": "http",
      "url": "http://127.0.0.1:8080/mcp"
    }
  }
}
```

不同客户端字段名可能不同，请选择 HTTP/Streamable HTTP 传输方式。

如果客户端只支持 SSE，可使用：

```text
http://127.0.0.1:8080/sse
```

配置完成后：

1. 保存客户端配置；
2. 重新加载 MCP 工具列表；
3. 新开会话或刷新当前会话；
4. 先执行一次只读查询确认链路。

如果客户端只支持 stdio，不适用 Compose 的 HTTP 服务，可直接使用本地二进制，
或使用 `docker run -i --rm` 以 stdio 方式启动。

## 8. 使用 Skill

Skill 文件位于：

```text
skills/rancher-ops/SKILL.md
```

将它加载到支持 Skill 的客户端中。Skill 负责约束流程：

- 先调用 `cluster_list` 将集群名称转换为 cluster ID
- 优先调用 `ops_*` 工具
- 区分 `forbidden`、`timeout`、`unavailable`、`not_found`
- 默认只读
- 变更必须先生成计划、展示 diff 和风险、等待显式确认

Skill 本身不是服务，也不会绕过 MCP 的权限、审计和只读策略。

## 9. 自然语言使用示例

### 9.1 集群发现

```text
列出当前 Rancher 中我能看到的集群。
```

预期调用：

```text
cluster_list
```

### 9.2 Namespace 定位

```text
在所有集群里搜索 aiart-release 这个 Namespace。
```

预期调用：

```text
ops_namespace_search
```

### 9.3 工作负载健康巡检

```text
检查 aiart-release 在各集群的 Deployment、StatefulSet、DaemonSet 健康状态，
列出不可用副本和 Warning Event。
```

预期调用：

```text
ops_workload_health
```

### 9.4 镜像版本一致性

```text
比较各集群 aiart-release 里的镜像版本，找出镜像不一致的工作负载。
```

预期调用：

```text
ops_image_inventory
```

### 9.5 资源汇总

```text
统计 aiart-release 在各集群的 CPU、内存 requests 和 limits，
如果 metrics-server 可用也返回实际用量。
```

预期调用：

```text
ops_resource_summary
```

### 9.6 域名对应服务定位

```text
https://moreshort.seaart.ai 这个域名在集群里对应哪个服务？
```

预期调用：

```text
ops_domain_route
```

一次调用即可返回集群、Namespace、Ingress、后端 Service 和匹配的工作负载与镜像；
已知集群或 Namespace 时在参数里传入 `clusters` / `namespace` 可进一步加速。

### 9.7 服务配置查询

```text
帮我查一下集群中 aiart-api 服务的 internalHost.searchSvc 配置内容是啥？
```

预期调用：

```text
ops_config_lookup
```

一次调用返回配置来源（env / ConfigMap / Secret）、对象名、key 和值；Secret 来源默认
返回 `***`，需要服务端设置 `show_sensitive_data=true` 且调用时传
`include_secret_values=true`。

### 9.8 日志和事件

```text
查看 c-xxxxx 集群 aiart-release 中 Pod app-xxx 最近 100 行日志。
```

预期调用：

```text
kubernetes_logs
```

```text
查看 c-xxxxx 集群 aiart-release 最近的 Warning Event。
```

预期调用：

```text
kubernetes_events 或 ops_workload_health
```

## 10. 变更计划与受控应用

### 10.1 默认只读

默认 `.env`：

```dotenv
RANCHER_MCP_READ_ONLY=true
```

此时可以调用 `ops_change_plan`，但 `ops_change_apply` 不会注册。

### 10.2 生成计划

```text
把 c-xxxxx 集群 aiart-release 下的 Deployment app 扩容到 3 个副本，
先生成变更计划，不要执行。
```

模型调用 `ops_change_plan`，返回：

- 目标集群 ID、名称、Namespace、资源类型和名称
- `resource_version`
- 统一 diff
- `risk`
- `warnings`
- `plan_id`
- `expires_at`

计划不超过配置的 `RANCHER_OPS_PLAN_TTL`，默认 10 分钟。

### 10.3 测试环境开放写入

只在隔离测试环境执行：

```dotenv
RANCHER_MCP_READ_ONLY=false
```

重建容器：

```bash
docker compose up -d --force-recreate
```

此时工具列表会增加 `ops_change_apply`。

### 10.4 显式确认

确认应用必须同时满足：

1. 用户已经看到完整计划、diff、风险、警告和过期时间；
2. 用户在**当前对话**中明确确认具体 `plan_id`；
3. 使用精确确认字符串 `APPLY <plan_id>`；
4. 使用计划返回的 `expected_resource_version`；
5. 计划未过期且调用者与计划创建者一致；
6. 当前资源的 `resourceVersion` 和原始哈希没有变化。

执行成功后，服务端会删除计划并回读资源逐条验证 Patch。失败、过期、冲突或验证
失败不会盲目重试，需要重新读取资源并生成新计划。

生产环境不要设置 `RANCHER_MCP_READ_ONLY=false`。

## 11. 审计、日志和监控

### 11.1 查看容器日志

```bash
docker compose logs -f
```

### 11.2 查看审计日志

```bash
docker compose exec rancher-ops-mcp cat /app/logs/audit.jsonl
```

复制到宿主机：

```bash
docker compose cp rancher-ops-mcp:/app/logs/audit.jsonl ./audit.jsonl
```

审计事件包含 request ID、调用者哈希、工具名、集群 ID、Namespace、结果和耗时，
不包含 Token 明文。

### 11.3 查看指标

```bash
curl -sS http://127.0.0.1:8080/metrics
```

主要指标：

```text
rancher_ops_mcp_tool_calls_total
rancher_ops_mcp_tool_duration_seconds
rancher_ops_mcp_cluster_request_errors_total
rancher_ops_mcp_policy_denials_total
rancher_ops_mcp_active_clusters
```

## 12. 常用运维命令

```bash
# 查看状态
docker compose ps

# 查看日志
docker compose logs -f

# 重启
docker compose restart

# 修改 .env 或配置后重建容器
docker compose up -d --force-recreate

# 更新代码后重新构建并启动
docker compose up -d --build

# 停止服务，保留审计卷
docker compose down

# 停止并删除审计卷
docker compose down -v
```

## 13. 故障排查

### 13.1 `docker compose up` 提示缺少必填变量

确认已完成：

```bash
cp .env.docker.example .env
```

并设置：

```dotenv
RANCHER_MCP_RANCHER_SERVER_URL=https://rancher.example.com
RANCHER_MCP_RANCHER_TOKEN=token-id:token-secret
```

### 13.2 Docker 构建时拉取镜像超时

如果出现 `auth.docker.io` 或 `registry-1.docker.io` 超时：

- 配置 Docker Desktop/daemon 的代理或镜像源；
- 确认能拉取 `golang:1.26.0-alpine` 和
  `cgr.dev/chainguard/wolfi-base`；
- 重新运行 `docker compose up -d --build`。

### 13.3 `/healthz` 返回 200，但 `rancher.available=false`

按顺序检查：

1. `RANCHER_MCP_RANCHER_SERVER_URL` 是否是容器可访问的地址；
2. Token 是否有效；
3. `RANCHER_MCP_RANCHER_CA_FILE` 是否指向容器内真实存在的文件；
4. CA 文件是否挂载进容器；
5. 容器网络是否允许访问 Rancher；
6. 是否误把 `rancher_tls_insecure` 和 `rancher_ca_file` 同时启用。

### 13.4 CA 验证失败

检查：

```bash
docker compose exec rancher-ops-mcp \
  ls -l /etc/rancher-ops/ca.pem
```

并确认 `docker-compose.yml` 中已取消 CA volume 注释。

### 13.5 MCP 客户端看不到工具

检查：

1. 客户端是否使用正确的 Streamable HTTP URL：
   `http://127.0.0.1:8080/mcp`；
2. 是否重新加载了 MCP 工具列表；
3. `docker compose logs` 是否有工具注册日志；
4. 如果客户端只支持 stdio，是否改用本地二进制或 `docker run -i`。

### 13.6 端口 8080 被占用

修改 `docker-compose.yml` 中的端口映射，例如：

```yaml
ports:
  - "127.0.0.1:18080:8080"
```

同时修改健康检查 URL 和 MCP 客户端 URL 为 `18080`。容器内部端口保持 `8080`。

## 14. 安全清单

- `.env` 权限设置为 `600`，不提交到仓库
- 默认保持 `RANCHER_MCP_READ_ONLY=true`
- 默认保持 `RANCHER_MCP_DISABLE_DESTRUCTIVE=true`
- 默认保持 `RANCHER_MCP_SHOW_SENSITIVE_DATA=false`
- 只在可信网络使用 HTTP 模式，当前端口仅绑定 `127.0.0.1`
- 不在日志、聊天或命令行参数中暴露 Token
- 生产环境不使用 `rancher_tls_insecure=true`
- 写操作只在测试环境临时开放，执行前必须查看计划并显式确认
