---
name: rancher-ops
description: Investigate and safely operate Rancher-managed Kubernetes clusters through the rancher-ops MCP tools. Use for multi-cluster namespace searches, workload health and image drift checks, resource summaries, logs/events, and explicitly confirmed change plans. Do not use for cloud infrastructure or Rancher lifecycle management.
---

# Rancher Ops

Use the `rancher-ops-mcp` tools as the source of truth for Rancher-managed
Kubernetes clusters. Prefer structured `ops_*` tools, then fall back to the
upstream `cluster_list` and `kubernetes_*` tools.

## Non-negotiable safety rules

1. Call `cluster_list` first and resolve every cluster display name to its
   returned cluster ID, unless a semantic `ops_*` tool resolves the cluster
   catalog internally (for example `ops_domain_route`). Never use a display
   name in a cluster parameter.
2. Keep operations read-only unless the user explicitly asks for a change.
3. Never expose tokens, kubeconfigs, Secret values, private keys, or raw
   credential-bearing URLs. Do not ask the user to paste credentials into chat.
4. Preserve failure classes:
   - `forbidden` means permission denied.
   - `timeout` means the request exceeded its deadline.
   - `unavailable` means Rancher, the cluster agent, or the network is unavailable.
   - `not_found` means the API explicitly confirmed absence.
   Never report `forbidden`, `timeout`, or `unavailable` as "does not exist".
5. Do not claim a cluster was checked when it was `skipped`. State the skip
   reason and the affected cluster.
6. Do not use curl or ad-hoc shell commands against Rancher when the MCP tools
   provide the operation.
7. Never call `ops_change_apply` without an explicit confirmation from the user
   in the current conversation after they have seen the full plan, diff, risk,
   warnings, and expiry. Never generate or treat a confirmation string as
   implicit approval.

## Tool selection

| User intent | Primary tool |
|---|---|
| Discover clusters and map names to IDs | `cluster_list` |
| Find which service/workload backs a domain or URL | `ops_domain_route` |
| Find a configuration value for a workload or Service | `ops_config_lookup` |
| Find a namespace across allowed active clusters | `ops_namespace_search` |
| Check workload readiness and warning events | `ops_workload_health` |
| Compare image versions across clusters | `ops_image_inventory` |
| Aggregate pod CPU/memory requests, limits, usage | `ops_resource_summary` |
| Inspect one resource or one cluster | `kubernetes_get`, `kubernetes_describe`, `kubernetes_workload_health` |
| Read pod logs | `kubernetes_logs` |
| Read or filter events | `kubernetes_events`, `kubernetes_event_summary` |
| Preview a single-resource change | `ops_change_plan` |
| Apply an explicitly confirmed plan | `ops_change_apply` only when present |

If a tool is absent, do not invent it. Use the closest permitted read-only tool
and state the limitation.

## Read-only workflow

1. Call `cluster_list` and map requested names to `id` values. If the user did
   not specify clusters, use the tools with an empty `clusters` list so the
   server applies its allowlist and active-cluster rules.
2. Choose the smallest relevant tool:
   - Domain/service mapping: `ops_domain_route` once with the domain or URL.
     Do not iterate `cluster_list` + `kubernetes_list` per cluster/namespace.
     Pass known `clusters` or `namespace` to narrow, then use the returned
     cluster ID and namespace for follow-up calls.
   - Configuration value lookup: `ops_config_lookup` once with `workload` and
     `key` (for example `aiart-api` and `internalHost.searchSvc`). It checks
     env vars, envFrom, key refs, mounted ConfigMaps/Secrets, and same-namespace
     name-convention objects. Do not scan all ConfigMaps/Secrets or call
     `kubernetes_get_all`. Secret-sourced values are returned as `***` unless
     the server enables `show_sensitive_data` and the caller passes
     `include_secret_values=true`.
   - Namespace location: `ops_namespace_search`.
   - Release health: `ops_workload_health`, then `ops_image_inventory` when the
     question mentions versions or drift.
   - Capacity/requests: `ops_resource_summary`; set `include_metrics=true` only
     when actual usage is requested.
   - Logs/events: filter to one known cluster ID and namespace first.
3. Keep results bounded. If `truncated=true`, say the output was truncated and
   summarize the complete `summary` counts instead of claiming there are only
   the returned rows.
4. Separate confirmed findings from unverified clusters:
   - Put confirmed matches and healthy workloads in the main findings.
   - List every `issues[]` entry with cluster name, status, and message.
   - Mention `summary.scanned_clusters`, `not_found`, and `duration_ms` when
     they materially affect confidence.
5. Use stable cluster names and IDs from the tool response. Do not infer that a
   cluster outside the allowlist is empty.

## Change workflow

`ops_change_plan` supports one workload resource per plan:
`Deployment`, `StatefulSet`, or `DaemonSet` in one namespace. Patches are
restricted to `/spec/*` and metadata labels/annotations; removal under `/spec`
is not supported by this tool.

1. Resolve the exact cluster ID, namespace, kind, and resource name.
2. Read the current state first using `ops_workload_health` or
   `kubernetes_get`.
3. Call `ops_change_plan` with the narrowest possible RFC 6902 patch.
   Do not use a whole-`/spec` replacement or include unrelated fields.
4. Show the user:
   - cluster and resource identity
   - `resource_version`
   - unified diff
   - `risk` and every warning
   - `plan_id` and `expires_at`
   - exact next-step consequence
5. Wait for an explicit human confirmation. A user saying "looks good",
   approving an earlier unrelated step, or asking to "check" is not confirmation
   to apply.
6. Only if the user explicitly confirms this exact `plan_id`, and only if
   `ops_change_apply` is registered, call it with:
   - `plan_id`
   - `confirmation`: exactly `APPLY <plan_id>`
   - `expected_resource_version`: the version from the plan
7. If `ops_change_apply` is absent, stop after presenting the plan and tell the
   user that write mode is disabled. Do not suggest bypassing policy.
8. If apply fails with an expired plan, resourceVersion conflict, owner mismatch,
   or confirmation mismatch, do not retry blindly. Re-read the resource and
   generate a new plan if the user still wants the change.

For a multi-cluster change, create and present one plan per cluster. Apply a
plan only after the user explicitly confirms that plan ID. Never treat one
confirmation as approval for unlisted plans or resources.

## Response format

### Read-only summary

```text
Scope: <clusters/namespace>
Result: <concise conclusion>

Findings:
- <cluster name> (<cluster id>): <finding>

Issues:
- <cluster name> (<cluster id>): <status> — <message>

Confidence/limits:
- <skipped/unavailable clusters, truncation, or tool limitations>
```

### Change plan summary

```text
Plan: <plan_id>
Target: <cluster name> (<cluster id>) / <namespace> / <kind>/<name>
Resource version: <resource_version>
Risk: <low|medium|high>
Expires: <expires_at>

Changes:
<short summary of the unified diff>

Warnings:
- <warning>

Confirmation required: reply explicitly to confirm this plan before execution.
```

Do not include raw Secret data or credentials in either format.
