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

func domainRouteTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name: "ops_domain_route",
			Description: "Resolve a domain or URL to its networking.k8s.io/v1 Ingress, backend Service, and matching workloads across allowed " +
				"Rancher clusters in one bounded call. Use this instead of scanning clusters and namespaces manually when checking which service backs a domain.",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"domain": map[string]any{
						"type":        "string",
						"description": "Domain or URL to resolve, e.g. moreshort.seaart.ai or https://moreshort.seaart.ai/path",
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
				Required: []string{"domain"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:       paramutil.BoolPtr(true),
			RequiresRancher:    paramutil.BoolPtr(true),
			RequiresKubernetes: paramutil.BoolPtr(true),
			ClusterSources:     []string{"rancher"},
		},
		Handler: handler.handleDomainRoute,
	}
}

func (t *Toolset) handleDomainRoute(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	rancherClient, steveClient, err := validateInspectionClients(client)
	if err != nil {
		return "", err
	}
	request, err := parseDomainRouteRequest(params, t.Config)
	if err != nil {
		return "", err
	}
	service, err := opsservice.NewDomainRouteService(rancherClient, steveClient, t.Policy, t.Config)
	if err != nil {
		return "", fmt.Errorf("initialize domain route lookup: %w", err)
	}
	service.SetMetrics(t.Metrics)
	result, err := service.Resolve(ctx, request, audit.RequestIDFromContext(ctx))
	if err != nil {
		return "", err
	}
	return marshalInspectionResult(result)
}

func parseDomainRouteRequest(
	params map[string]interface{},
	cfg opsservice.Config,
) (opsservice.DomainRouteRequest, error) {
	domain, err := paramutil.ExtractRequiredString(params, "domain")
	if err != nil {
		return opsservice.DomainRouteRequest{}, err
	}
	clusters, err := extractStringSlice(params, "clusters")
	if err != nil {
		return opsservice.DomainRouteRequest{}, err
	}
	maxConcurrency, timeout := extractInspectionLimits(params, cfg)
	return opsservice.DomainRouteRequest{
		Domain:          domain,
		Namespace:       paramutil.ExtractOptionalString(params, paramutil.ParamNamespace),
		Clusters:        clusters,
		IncludeInactive: paramutil.ExtractBool(params, "include_inactive", false),
		Fresh:           paramutil.ExtractBool(params, "fresh", false),
		MaxConcurrency:  maxConcurrency,
		Timeout:         timeout,
	}, nil
}
