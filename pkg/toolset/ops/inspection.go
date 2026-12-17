package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/futuretea/rancher-mcp-server/internal/audit"
	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset/paramutil"
)

func workloadHealthTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name:        "ops_workload_health",
			Description: "Summarize Deployment, StatefulSet, and DaemonSet health across allowed Rancher clusters",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"namespace": map[string]any{
						"type":        "string",
						"description": "Exact namespace name (DNS-1123 label)",
					},
					"clusters": map[string]any{
						"type":        "array",
						"description": "Optional Rancher cluster IDs; empty searches all allowed active clusters",
						"items":       map[string]any{"type": "string"},
						"default":     []any{},
					},
					"kinds": map[string]any{
						"type":        "array",
						"description": "Workload kinds to inspect; empty means all three",
						"items": map[string]any{
							"type": "string",
							"enum": []string{"deployment", "statefulset", "daemonset"},
						},
						"default": []any{},
					},
					"label_selector": map[string]any{
						"type":        "string",
						"description": "Optional Kubernetes label selector",
						"default":     "",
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
				Required: []string{"namespace"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:       paramutil.BoolPtr(true),
			RequiresRancher:    paramutil.BoolPtr(true),
			RequiresKubernetes: paramutil.BoolPtr(true),
			ClusterSources:     []string{"rancher"},
		},
		Handler: handler.handleWorkloadHealth,
	}
}

func imageInventoryTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name:        "ops_image_inventory",
			Description: "Inventory workload images across allowed Rancher clusters and report version drift",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"namespace": map[string]any{
						"type":        "string",
						"description": "Exact namespace name (DNS-1123 label)",
					},
					"clusters": map[string]any{
						"type":        "array",
						"description": "Optional Rancher cluster IDs; empty searches all allowed active clusters",
						"items":       map[string]any{"type": "string"},
						"default":     []any{},
					},
					"workload_name": map[string]any{
						"type":        "string",
						"description": "Optional exact workload name",
						"default":     "",
					},
					"label_selector": map[string]any{
						"type":        "string",
						"description": "Optional Kubernetes label selector",
						"default":     "",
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
				Required: []string{"namespace"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:       paramutil.BoolPtr(true),
			RequiresRancher:    paramutil.BoolPtr(true),
			RequiresKubernetes: paramutil.BoolPtr(true),
			ClusterSources:     []string{"rancher"},
		},
		Handler: handler.handleImageInventory,
	}
}

func resourceSummaryTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name:        "ops_resource_summary",
			Description: "Aggregate pod CPU and memory requests, limits, and optional usage across allowed Rancher clusters",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"namespace": map[string]any{
						"type":        "string",
						"description": "Exact namespace name (DNS-1123 label)",
					},
					"clusters": map[string]any{
						"type":        "array",
						"description": "Optional Rancher cluster IDs; empty searches all allowed active clusters",
						"items":       map[string]any{"type": "string"},
						"default":     []any{},
					},
					"group_by": map[string]any{
						"type":        "string",
						"description": "Aggregation dimension: namespace or label",
						"enum":        []string{"namespace", "label"},
						"default":     "namespace",
					},
					"group_by_key": map[string]any{
						"type":        "string",
						"description": "Label key when group_by=label",
						"default":     "",
					},
					"label_selector": map[string]any{
						"type":        "string",
						"description": "Optional Kubernetes label selector",
						"default":     "",
					},
					"include_metrics": map[string]any{
						"type":        "boolean",
						"description": "Include metrics-server CPU and memory usage when available",
						"default":     false,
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
				Required: []string{"namespace"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:       paramutil.BoolPtr(true),
			RequiresRancher:    paramutil.BoolPtr(true),
			RequiresKubernetes: paramutil.BoolPtr(true),
			ClusterSources:     []string{"rancher"},
		},
		Handler: handler.handleResourceSummary,
	}
}

func (t *Toolset) handleWorkloadHealth(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	rancherClient, steveClient, err := validateInspectionClients(client)
	if err != nil {
		return "", err
	}
	request, err := parseWorkloadHealthRequest(params, t.Config)
	if err != nil {
		return "", err
	}
	service, err := opsservice.NewInspectionService(rancherClient, steveClient, t.Policy, t.Config)
	if err != nil {
		return "", fmt.Errorf("initialize workload health inspection: %w", err)
	}
	service.SetMetrics(t.Metrics)
	result, err := service.InspectWorkloadHealth(ctx, request, audit.RequestIDFromContext(ctx))
	if err != nil {
		return "", err
	}
	return marshalInspectionResult(result)
}

func (t *Toolset) handleImageInventory(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	rancherClient, steveClient, err := validateInspectionClients(client)
	if err != nil {
		return "", err
	}
	request, err := parseImageInventoryRequest(params, t.Config)
	if err != nil {
		return "", err
	}
	service, err := opsservice.NewInspectionService(rancherClient, steveClient, t.Policy, t.Config)
	if err != nil {
		return "", fmt.Errorf("initialize image inventory: %w", err)
	}
	service.SetMetrics(t.Metrics)
	result, err := service.InspectImages(ctx, request, audit.RequestIDFromContext(ctx))
	if err != nil {
		return "", err
	}
	return marshalInspectionResult(result)
}

func (t *Toolset) handleResourceSummary(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	rancherClient, steveClient, err := validateInspectionClients(client)
	if err != nil {
		return "", err
	}
	request, err := parseResourceSummaryRequest(params, t.Config)
	if err != nil {
		return "", err
	}
	service, err := opsservice.NewResourceSummaryService(rancherClient, steveClient, t.Policy, t.Config)
	if err != nil {
		return "", fmt.Errorf("initialize resource summary: %w", err)
	}
	service.SetMetrics(t.Metrics)
	result, err := service.Summarize(ctx, request, audit.RequestIDFromContext(ctx))
	if err != nil {
		return "", err
	}
	return marshalInspectionResult(result)
}

func validateInspectionClients(client interface{}) (*rancherapi.Client, *steve.Client, error) {
	rancherClient, err := validateRancherClient(client)
	if err != nil {
		return nil, nil, err
	}
	steveClient, err := toolset.ValidateSteveClient(client)
	if err != nil {
		return nil, nil, err
	}
	return rancherClient, steveClient, nil
}

func parseWorkloadHealthRequest(
	params map[string]interface{},
	cfg opsservice.Config,
) (opsservice.WorkloadHealthRequest, error) {
	namespace, err := paramutil.ExtractRequiredString(params, paramutil.ParamNamespace)
	if err != nil {
		return opsservice.WorkloadHealthRequest{}, err
	}
	clusters, err := extractStringSlice(params, "clusters")
	if err != nil {
		return opsservice.WorkloadHealthRequest{}, err
	}
	kinds, err := extractStringSlice(params, "kinds")
	if err != nil {
		return opsservice.WorkloadHealthRequest{}, err
	}
	maxConcurrency, timeout := extractInspectionLimits(params, cfg)
	return opsservice.WorkloadHealthRequest{
		Clusters:        clusters,
		Namespace:       namespace,
		Kinds:           kinds,
		LabelSelector:   paramutil.ExtractOptionalString(params, "label_selector"),
		IncludeInactive: paramutil.ExtractBool(params, "include_inactive", false),
		Fresh:           paramutil.ExtractBool(params, "fresh", false),
		MaxConcurrency:  maxConcurrency,
		Timeout:         timeout,
	}, nil
}

func parseImageInventoryRequest(
	params map[string]interface{},
	cfg opsservice.Config,
) (opsservice.ImageInventoryRequest, error) {
	namespace, err := paramutil.ExtractRequiredString(params, paramutil.ParamNamespace)
	if err != nil {
		return opsservice.ImageInventoryRequest{}, err
	}
	clusters, err := extractStringSlice(params, "clusters")
	if err != nil {
		return opsservice.ImageInventoryRequest{}, err
	}
	maxConcurrency, timeout := extractInspectionLimits(params, cfg)
	return opsservice.ImageInventoryRequest{
		Clusters:        clusters,
		Namespace:       namespace,
		WorkloadName:    paramutil.ExtractOptionalString(params, "workload_name"),
		LabelSelector:   paramutil.ExtractOptionalString(params, "label_selector"),
		IncludeInactive: paramutil.ExtractBool(params, "include_inactive", false),
		Fresh:           paramutil.ExtractBool(params, "fresh", false),
		MaxConcurrency:  maxConcurrency,
		Timeout:         timeout,
	}, nil
}

func parseResourceSummaryRequest(
	params map[string]interface{},
	cfg opsservice.Config,
) (opsservice.ResourceSummaryRequest, error) {
	namespace, err := paramutil.ExtractRequiredString(params, paramutil.ParamNamespace)
	if err != nil {
		return opsservice.ResourceSummaryRequest{}, err
	}
	clusters, err := extractStringSlice(params, "clusters")
	if err != nil {
		return opsservice.ResourceSummaryRequest{}, err
	}
	maxConcurrency, timeout := extractInspectionLimits(params, cfg)
	return opsservice.ResourceSummaryRequest{
		Clusters:        clusters,
		Namespace:       namespace,
		GroupBy:         paramutil.ExtractOptionalStringWithDefault(params, "group_by", "namespace"),
		GroupByKey:      paramutil.ExtractOptionalString(params, "group_by_key"),
		LabelSelector:   paramutil.ExtractOptionalString(params, "label_selector"),
		IncludeMetrics:  paramutil.ExtractBool(params, "include_metrics", false),
		IncludeInactive: paramutil.ExtractBool(params, "include_inactive", false),
		Fresh:           paramutil.ExtractBool(params, "fresh", false),
		MaxConcurrency:  maxConcurrency,
		Timeout:         timeout,
	}, nil
}

func extractInspectionLimits(params map[string]interface{}, cfg opsservice.Config) (int, time.Duration) {
	maxConcurrency := int(paramutil.ExtractInt64(params, "max_concurrency", int64(cfg.MaxConcurrency)))
	timeoutSeconds := paramutil.ExtractInt64(params, "timeout_seconds", 0)
	var timeout time.Duration
	if timeoutSeconds > 0 {
		timeout = time.Duration(timeoutSeconds) * time.Second
	}
	return maxConcurrency, timeout
}

func marshalInspectionResult(value any) (string, error) {
	output, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode inspection result: %w", err)
	}
	return string(output), nil
}
