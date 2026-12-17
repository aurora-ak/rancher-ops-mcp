# 05 分阶段实施计划

## 当前进度（2026-12-16）

已完成：

- Phase 0-2：记录上游 `v0.9.0` 基线，引入上游工程和本地 Makefile 质量门禁。
- Phase 3：强类型配置、默认只读/禁用破坏性、集群和 Namespace 策略、配置校验。
- Phase 4：Rancher v3 集群目录客户端、30 秒 TTL 缓存、`fresh` 绕过、稳定排序、
  上下文超时和响应大小限制。
- Phase 5：`ops_namespace_search` MCP 工具、并发上限、单集群/总超时、
  403/404/超时/不可用分类、稳定排序、MCP 集成测试。
- Phase 6：`ops_workload_health` 和 `ops_image_inventory`，覆盖工作负载健康、
  Warning Event、镜像仓库/tag/digest 和跨集群镜像漂移。
- `ops_resource_summary`：Pod requests/limits、init 容器有效值、Pod overhead
  和可选 metrics-server 用量。
- `ops_domain_route`：单次并发将域名/URL 解析为 Ingress、Service 和匹配的
  Deployment/StatefulSet/DaemonSet，支持 wildcard host、Namespace 白名单和
  后端 Service 错误分类。
- `ops_config_lookup`：按工作负载/Service 名与配置 key 一次解析 env、
  envFrom、configMapKeyRef/secretKeyRef、挂载 ConfigMap/Secret 及同 Namespace
  命名约定对象，支持 YAML/JSON/properties 点分路径和 Secret 脱敏。
- Phase 7：全工具调用 JSONL 审计、request ID、Token 哈希、Prometheus 指标、
  Rancher GET 退避重试。
- Phase 8：`ops_change_plan` 和默认关闭的 `ops_change_apply`，覆盖单资源范围
  校验、diff、风险、计划过期、调用者绑定、精确确认、`resourceVersion` 冲突、
  原始哈希校验和写后验证。
- TLS 基线：`rancher_ca_file` 已统一应用于 Norman、Steve 和 ops Rancher 客户端。
- Phase 9：已提供 `skills/rancher-ops/SKILL.md`，包含只读巡检和变更确认 SOP。

未开放：

- 删除、驱逐、drain、exec 等破坏性操作仍默认禁用。
- 尚未连接真实测试 Rancher 做人工写操作验收；当前写链路只通过 fake 测试验证。
- 发布打包、签名和多平台产物尚未完成。

本文档按可执行顺序描述每一步、产出物和验收标准。原则是：

> 基线先跑通，再写定制代码；只读先交付，再开放写操作。

## Phase 0：技术基线确认

### 目标

确认上游版本、Go 工具链、运行方式和许可证要求。

### 任务

1. 在 `UPSTREAM.md` 记录：
   - 仓库地址
   - `v0.9.0`
   - 对应 commit
   - license
   - 同步日期
2. 检查上游 `go.mod` 最低 Go 版本。
3. 安装对应 Go 版本；本机当前 Go 1.24.4，不足以构建声明 Go 1.26.0+ 的上游。
4. 决定 fork 方式：
   - 推荐 fork 上游后新建内部提交
   - 不直接下载 ZIP 后覆盖历史
5. 建立 `main`、`develop` 和 feature 分支约定。

### 验收

```bash
go version
git remote -v
git log --oneline -5
```

结果可重现，README 和 `UPSTREAM.md` 记录一致。

## Phase 1：运行上游只读 Server

### 目标

不写任何业务代码，先用上游验证 Rancher 连通性、认证和工具行为。

### 任务

1. 生成 Rancher 只读 API Token。
2. 将 Token 放入本机 Secret/环境变量，不提交到仓库。
3. 配置 CA；如果暂时使用内部自签证书，仅允许开发环境 TLS insecure。
4. 启动上游 MCP Server：

```bash
npx -y @futuretea/rancher-mcp-server@0.9.0 \
  --rancher-server-url https://rancher.example.com \
  --read-only=true \
  --toolsets rancher,kubernetes
```

5. 在 MCP Inspector 或客户端中调用：
   - `cluster_list`
   - `kubernetes_list` 查询 Namespace
   - `kubernetes_get` 查询 Pod/Deployment
6. 记录实际工具 schema 和返回格式。

### 验收

- 能列出当前 Rancher 的集群。
- 能查询指定集群中的 Namespace。
- 能区分成功、403 和 404。
- Token 未出现在日志和配置仓库中。

### 当前环境验证样例

```text
Namespace: aiart-release
Expected match: cluster ID c-m2qcn
Cluster name: gcp-seaart-prod-us-west1
```

该样例仅作为只读验收数据，不作为生产逻辑硬编码。

## Phase 2：Fork 与基础工程

### 目标

建立可维护的内部 fork 和工程门禁。

### 任务

1. Fork 上游并检出基线 tag。
2. 添加上游追踪文档。
3. 新增以下目录：
   - `internal/ops`
   - `internal/policy`
   - `internal/audit`
   - `internal/observability`
4. 添加 Makefile：

```makefile
fmt:
	go fmt ./...

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

lint:
	golangci-lint run

check: fmt vet test race
```

5. 配置 CI：格式化、vet、测试、race、依赖漏洞。
6. 添加基础 issue/PR 模板。

### 验收

- 空实现能编译。
- CI 全绿。
- 上游文件修改量可追踪。
- `git diff upstream/v0.9.0` 只包含明确的内部改动。

## Phase 3：配置与安全策略

### 目标

把所有运行参数收敛到强类型配置，并默认只读。

### 代码任务

1. 定义 `Config`：
   - Rancher URL
   - Token
   - CA
   - Timeout
   - Concurrency
   - Toolset
   - ReadOnly
   - Allowed clusters/namespaces
   - Audit
2. 实现配置校验：
   - URL 必须为 HTTPS
   - Timeout 必须 > 0 且不超过上限
   - 并发必须位于 1-32
   - 白名单 cluster ID 必须格式合法
3. 实现 `policy.Engine`：
   - `AuthorizeRead`
   - `AuthorizePlan`
   - `AuthorizeWrite`
   - `AuthorizeDestructive`
4. 增加单元测试。

### 验收

- 默认配置 `read_only=true`、`disable_destructive=true`。
- 白名单外集群在执行 HTTP 前即被拒绝。
- Secret、Token 不会出现在配置日志中。

## Phase 4：集群目录与 Rancher Client

### 目标

提供稳定的集群列表、过滤和缓存。

### 代码任务

1. 定义领域模型：

```go
type Cluster struct {
    ID      string
    Name    string
    State   string
    Version string
    Provider string
}
```

2. 实现 `/v3/clusters?limit=-1` 客户端。
3. 实现分页、超时、错误映射和响应大小限制。
4. 实现 30 秒 TTL 缓存和 `fresh` 绕过。
5. 实现 stable sort。
6. 测试：
   - 空列表
   - 非 active 集群
   - 403
   - 5xx
   - 非法 JSON
   - 缓存并发

### 验收

- 20 个集群能在 1.5 秒内返回。
- cluster ID 和名称映射准确。
- 缓存命中可观测。

## Phase 5：跨集群 Namespace 搜索

### 目标

交付第一个自定义高价值工具 `ops_namespace_search`。

### 代码任务

1. 实现 fan-out orchestrator。
2. 使用并发上限、每集群 timeout 和总 timeout。
3. 查询 `/v3/clusters/{id}/namespaces?name={name}&limit=1`。
4. 分类结果：
   - 200 且存在：`found`
   - 明确空结果/404：`not_found`
   - 401/403：`forbidden`
   - context deadline：`timeout`
   - TLS/连接/agent 离线：`unavailable`
5. 返回 summary、matches、issues。
6. 在 MCP 中注册 `ops_namespace_search`。
7. 添加测试：20 集群、部分失败、全部超时、白名单过滤。

### 验收

```text
搜索 aiart-release：
- 命中集群可定位
- 单个 403 不会中断整体查询
- 结果稳定排序
- P95 <= 5 秒
- 错误不会被误报为 not_found
```

## Phase 6：批量只读巡检

### 目标

交付 `ops_workload_health` 和 `ops_image_inventory`。

### 代码任务

1. 列出 Deployment/StatefulSet/DaemonSet。
2. 聚合 ready/desired、镜像、不可用副本。
3. 查询相关 Event。
4. 查询 Pod 状态和有限日志。
5. 大输出分页和摘要。
6. 脱敏注解中的敏感字段。

### 验收

- 可对指定 Namespace 输出跨集群健康摘要。
- 可列出镜像版本不一致项。
- 日志默认不超过 100 行。
- 结果不超过 256 KiB。

## Phase 7：审计与可观测性

### 目标

所有调用都有 request ID、耗时、结果和策略决策。

### 代码任务

1. 引入 request ID。
2. 编写 JSONL 审计 writer。
3. 添加敏感字段脱敏测试。
4. 添加 Prometheus 指标（可选）：
   - tool_calls_total
   - tool_duration_seconds
   - cluster_request_errors_total
   - policy_denials_total
5. 日志和审计分离。

### 验收

- 任意一次调用可通过 request ID 追踪。
- 审计中没有 Token/Secret。
- 写操作 100% 记录。

## Phase 8：变更计划与写操作

### 目标

在测试环境实现受控写入，生产默认不可用。

### 代码任务

1. 实现 `ops_change_plan`。
2. 保存内存中的短期计划。
3. 计算 diff、风险和影响范围。
4. 实现 `ops_change_apply`。
5. 校验 resourceVersion，防止并发覆盖。
6. 写后验证并输出结果。
7. 关闭默认写权限；单独配置 production-write profile。

### 验收

- 未生成计划不能执行。
- 计划过期不能执行。
- resourceVersion 变化时拒绝执行。
- 写操作只影响计划中的资源。
- 全流程有审计。

## Phase 9：Agent Skill

### 目标

创建 `rancher-ops` Skill，把工具组合成稳定运维流程。

### Skill 内容

1. 首先阅读 `cluster_list`
2. 将集群名称转换为 ID
3. 根据问题选择工具：
   - 域名定位服务：`ops_domain_route`
   - 查询服务配置：`ops_config_lookup`
   - Namespace 定位：`ops_namespace_search`
   - 工作负载状态：`ops_workload_health`
   - 镜像版本：`ops_image_inventory`
   - 日志：`kubernetes_logs`
   - 变更：`ops_change_plan`
4. 默认只读
5. 写操作强制确认
6. 输出固定摘要结构
7. 拒绝把 403/超时报告为“不存在”

### 验收

- 新会话能用自然语言触发完整只读流程。
- Skill 不包含 Token。
- Skill 不会直接调用未授权的写工具。

## Phase 10：发布与内部推广

### 任务

1. 生成 macOS/Linux 二进制。
2. 生成 Docker 镜像（可选）。
3. 编写安装文档和 MCP 配置样例。
4. 创建只读和生产写入两个 profile。
5. 先在非生产集群试运行。
6. 收集至少一周调用指标和误报。
7. 发布 `v1.0.0` 内部版本。

### 验收

- 新机器可在 10 分钟内完成安装和只读配置。
- 回滚文档已验证。
- 只读模式运行稳定。
- 写模式需要单独授权。

## 推荐开发顺序

```text
Phase 0 -> Phase 1 -> Phase 2 -> Phase 3 -> Phase 4
        -> Phase 5 -> Phase 6 -> Phase 7 -> Phase 8
        -> Phase 9 -> Phase 10
```

禁止跳过 Phase 1 和 Phase 3 直接开发写操作。
