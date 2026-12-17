// Package ops exposes the read-only cross-cluster operations toolset.
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/futuretea/rancher-mcp-server/internal/audit"
	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	"github.com/futuretea/rancher-mcp-server/internal/policy"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset/paramutil"
)

// Toolset implements the ops-prefixed MCP tools.
type Toolset struct {
	Config       opsservice.Config
	Policy       *policy.Engine
	Metrics      opsservice.Metrics
	Plans        *opsservice.PlanStore
	WriteEnabled bool
}

var _ toolset.Toolset = (*Toolset)(nil)

// GetName returns the MCP toolset name.
func (t *Toolset) GetName() string {
	return "ops"
}

// GetDescription describes the cross-cluster operations toolset.
func (t *Toolset) GetDescription() string {
	return "Cross-cluster Rancher operations with policy checks and bounded fan-out"
}

// GetTools returns the ops tool definitions.
func (t *Toolset) GetTools(_ interface{}) []toolset.ServerTool {
	if t.Plans == nil {
		t.Plans = opsservice.NewPlanStore(t.Config.PlanTTL)
	}
	tools := []toolset.ServerTool{
		namespaceSearchTool(t),
		workloadHealthTool(t),
		imageInventoryTool(t),
		resourceSummaryTool(t),
		domainRouteTool(t),
		configLookupTool(t),
		changePlanTool(t),
	}
	if t.WriteEnabled {
		tools = append(tools, changeApplyTool(t))
	}
	return tools
}

func namespaceSearchTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name:        "ops_namespace_search",
			Description: "Search all allowed active Rancher clusters for one exact namespace name",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"name": map[string]any{
						"type":        "string",
						"description": "Exact namespace name (DNS-1123 label)",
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
						"description": "Bypass the server-side cluster catalog cache",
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
				Required: []string{"name"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:    paramutil.BoolPtr(true),
			RequiresRancher: paramutil.BoolPtr(true),
			ClusterSources:  []string{"rancher"},
		},
		Handler: handler.handleNamespaceSearch,
	}
}

func (t *Toolset) handleNamespaceSearch(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	rancherClient, err := validateRancherClient(client)
	if err != nil {
		return "", err
	}
	request, err := parseNamespaceSearchRequest(params, t.Config)
	if err != nil {
		return "", err
	}
	service, err := opsservice.NewService(rancherClient, rancherClient, t.Policy, t.Config)
	if err != nil {
		return "", fmt.Errorf("initialize namespace search: %w", err)
	}
	service.SetMetrics(t.Metrics)
	result, err := service.SearchNamespace(ctx, request, audit.RequestIDFromContext(ctx))
	if err != nil {
		return "", err
	}
	output, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode namespace search result: %w", err)
	}
	return string(output), nil
}

func validateRancherClient(client interface{}) (*rancherapi.Client, error) {
	combined, ok := client.(*toolset.CombinedClient)
	if !ok || combined == nil {
		return nil, errors.New("ops tools require the combined Rancher client")
	}
	if combined.Rancher == nil {
		if combined.RancherInitCause() != nil {
			return nil, fmt.Errorf("Rancher ops client is unavailable: %v", combined.RancherInitCause())
		}
		return nil, errors.New("Rancher ops client is unavailable, please configure Rancher credentials")
	}
	return combined.Rancher, nil
}

func parseNamespaceSearchRequest(params map[string]interface{}, cfg opsservice.Config) (opsservice.NamespaceSearchRequest, error) {
	name, err := paramutil.ExtractRequiredString(params, paramutil.ParamName)
	if err != nil {
		return opsservice.NamespaceSearchRequest{}, err
	}
	clusters, err := extractStringSlice(params, "clusters")
	if err != nil {
		return opsservice.NamespaceSearchRequest{}, err
	}
	request := opsservice.NamespaceSearchRequest{
		Name:            name,
		Clusters:        clusters,
		IncludeInactive: paramutil.ExtractBool(params, "include_inactive", false),
		Fresh:           paramutil.ExtractBool(params, "fresh", false),
		MaxConcurrency:  int(paramutil.ExtractInt64(params, "max_concurrency", int64(cfg.MaxConcurrency))),
	}
	timeoutSeconds := paramutil.ExtractInt64(params, "timeout_seconds", 0)
	if timeoutSeconds > 0 {
		request.Timeout = time.Duration(timeoutSeconds) * time.Second
	}
	return request, nil
}

func extractStringSlice(params map[string]interface{}, key string) ([]string, error) {
	raw, exists := params[key]
	if !exists || raw == nil {
		return nil, nil
	}
	switch values := raw.(type) {
	case []string:
		return append([]string(nil), values...), nil
	case []interface{}:
		result := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%s must contain only strings", key)
			}
			result = append(result, text)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("%s must be an array of strings", key)
	}
}
