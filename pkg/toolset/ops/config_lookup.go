package ops

import (
	"context"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/futuretea/rancher-mcp-server/internal/audit"
	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset/paramutil"
)

func configLookupTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name: "ops_config_lookup",
			Description: "Look up one configuration key for a workload or Service across allowed Rancher clusters in one bounded call. " +
				"Resolves env vars, envFrom, configMapKeyRef/secretKeyRef, mounted ConfigMaps/Secrets, and same-namespace name-convention objects, " +
				"including dotted keys like internalHost.searchSvc inside YAML/JSON/properties content. Use this instead of scanning all " +
				"ConfigMaps/Secrets or calling kubernetes_get_all when asked what a service's configuration value is.",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"workload": map[string]any{
						"type":        "string",
						"description": "Workload or Service name to locate (exact match preferred, partial and Service selector fallback), e.g. aiart-api",
					},
					"key": map[string]any{
						"type":        "string",
						"description": "Configuration key or dotted path to resolve, e.g. internalHost.searchSvc",
					},
					"namespace": map[string]any{
						"type":        "string",
						"description": "Optional exact namespace filter (DNS-1123 label); empty scans all allowed namespaces",
						"default":     "",
					},
					"clusters": map[string]any{
						"type":        "array",
						"description": "Optional Rancher cluster IDs; empty searches all allowed active clusters",
						"items":       map[string]any{"type": "string"},
						"default":     []any{},
					},
					"include_inactive": map[string]any{
						"type":        "boolean",
						"description": "Include clusters whose Rancher state is not active",
						"default":     false,
					},
					"fresh": map[string]any{
						"type":        "boolean",
						"description": "Bypass the server-side Rancher cluster catalog cache",
						"default":     false,
					},
					"include_secret_values": map[string]any{
						"type":        "boolean",
						"description": "Return values found in Kubernetes Secrets. Requires server show_sensitive_data=true; otherwise Secret values are masked as ***",
						"default":     false,
					},
					"max_concurrency": map[string]any{
						"type":        "integer",
						"description": "Maximum concurrent cluster requests; capped by server configuration",
						"minimum":     1,
						"maximum":     32,
					},
					"timeout_seconds": map[string]any{
						"type":        "integer",
						"description": "Total fan-out timeout in seconds; capped by server configuration",
						"minimum":     1,
						"maximum":     120,
					},
				},
				Required: []string{"workload", "key"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:       paramutil.BoolPtr(true),
			RequiresRancher:    paramutil.BoolPtr(true),
			RequiresKubernetes: paramutil.BoolPtr(true),
			ClusterSources:     []string{"rancher"},
		},
		Handler: handler.handleConfigLookup,
	}
}

func (t *Toolset) handleConfigLookup(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	rancherClient, steveClient, err := validateInspectionClients(client)
	if err != nil {
		return "", err
	}
	request, err := parseConfigLookupRequest(params, t.Config)
	if err != nil {
		return "", err
	}
	service, err := opsservice.NewConfigLookupService(rancherClient, steveClient, t.Policy, t.Config)
	if err != nil {
		return "", fmt.Errorf("initialize config lookup: %w", err)
	}
	service.SetMetrics(t.Metrics)
	result, err := service.Resolve(ctx, request, audit.RequestIDFromContext(ctx))
	if err != nil {
		return "", err
	}
	return marshalInspectionResult(result)
}

func parseConfigLookupRequest(
	params map[string]interface{},
	cfg opsservice.Config,
) (opsservice.ConfigLookupRequest, error) {
	workload, err := paramutil.ExtractRequiredString(params, "workload")
	if err != nil {
		return opsservice.ConfigLookupRequest{}, err
	}
	key, err := paramutil.ExtractRequiredString(params, "key")
	if err != nil {
		return opsservice.ConfigLookupRequest{}, err
	}
	clusters, err := extractStringSlice(params, "clusters")
	if err != nil {
		return opsservice.ConfigLookupRequest{}, err
	}
	maxConcurrency, timeout := extractInspectionLimits(params, cfg)
	return opsservice.ConfigLookupRequest{
		Workload:            workload,
		Key:                 key,
		Namespace:           paramutil.ExtractOptionalString(params, paramutil.ParamNamespace),
		Clusters:            clusters,
		IncludeInactive:     paramutil.ExtractBool(params, "include_inactive", false),
		Fresh:               paramutil.ExtractBool(params, "fresh", false),
		IncludeSecretValues: paramutil.ExtractBool(params, "include_secret_values", false),
		MaxConcurrency:      maxConcurrency,
		Timeout:             timeout,
	}, nil
}
