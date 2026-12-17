package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/futuretea/rancher-mcp-server/internal/audit"
	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset/paramutil"
)

func changePlanTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name:        "ops_change_plan",
			Description: "Preview a scoped JSON Patch for one workload and store a short-lived in-memory change plan",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"cluster_id": map[string]any{
						"type":        "string",
						"description": "Rancher cluster ID returned by cluster_list",
					},
					"kind": map[string]any{
						"type":        "string",
						"description": "Workload kind",
						"enum":        []string{"deployment", "statefulset", "daemonset"},
					},
					"api_version": map[string]any{
						"type":        "string",
						"description": "Workload API version",
						"enum":        []string{"apps/v1"},
						"default":     "apps/v1",
					},
					"namespace": map[string]any{
						"type":        "string",
						"description": "Exact namespace name",
					},
					"name": map[string]any{
						"type":        "string",
						"description": "Exact workload name",
					},
					"patch": map[string]any{
						"type":        "array",
						"description": "RFC 6902 patch limited to spec fields and metadata labels/annotations; remove is metadata-only",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"op", "path"},
							"properties": map[string]any{
								"op": map[string]any{
									"type": "string",
									"enum": []string{"add", "replace", "remove", "test"},
								},
								"path":  map[string]any{"type": "string"},
								"value": map[string]any{},
							},
						},
					},
				},
				Required: []string{"cluster_id", "kind", "namespace", "name", "patch"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:       paramutil.BoolPtr(true),
			RequiresRancher:    paramutil.BoolPtr(true),
			RequiresKubernetes: paramutil.BoolPtr(true),
			ClusterSources:     []string{"rancher"},
		},
		Handler: handler.handleChangePlan,
	}
}

func changeApplyTool(handler *Toolset) toolset.ServerTool {
	return toolset.ServerTool{
		Tool: mcp.Tool{
			Name:        "ops_change_apply",
			Description: "Apply one confirmed, unexpired change plan after resourceVersion revalidation and verify the result",
			InputSchema: mcp.ToolInputSchema{
				Type: "object",
				Properties: map[string]any{
					"plan_id": map[string]any{
						"type":        "string",
						"description": "plan_id returned by ops_change_plan",
					},
					"confirmation": map[string]any{
						"type":        "string",
						"description": "Exact confirmation string: APPLY <plan_id>",
					},
					"expected_resource_version": map[string]any{
						"type":        "string",
						"description": "resource_version returned by ops_change_plan",
					},
				},
				Required: []string{"plan_id", "confirmation", "expected_resource_version"},
			},
		},
		Annotations: toolset.ToolAnnotations{
			ReadOnlyHint:       paramutil.BoolPtr(false),
			DestructiveHint:    paramutil.BoolPtr(false),
			RequiresRancher:    paramutil.BoolPtr(true),
			RequiresKubernetes: paramutil.BoolPtr(true),
			ClusterSources:     []string{"rancher"},
		},
		Handler: handler.handleChangeApply,
	}
}

func (t *Toolset) handleChangePlan(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	rancherClient, steveClient, err := validateInspectionClients(client)
	if err != nil {
		return "", err
	}
	request, err := parseChangePlanRequest(params)
	if err != nil {
		return "", err
	}
	service, err := t.newChangeService(rancherClient, steveClient)
	if err != nil {
		return "", err
	}
	result, err := service.CreatePlan(
		ctx,
		request,
		audit.ActorFromContext(ctx),
		audit.RequestIDFromContext(ctx),
	)
	if err != nil {
		return "", err
	}
	return marshalInspectionResult(result)
}

func (t *Toolset) handleChangeApply(
	ctx context.Context,
	client interface{},
	params map[string]interface{},
) (string, error) {
	if !t.WriteEnabled {
		return "", errors.New("write operations are disabled in read-only mode")
	}
	rancherClient, steveClient, err := validateInspectionClients(client)
	if err != nil {
		return "", err
	}
	request, err := parseChangeApplyRequest(params)
	if err != nil {
		return "", err
	}
	service, err := t.newChangeService(rancherClient, steveClient)
	if err != nil {
		return "", err
	}
	result, err := service.ApplyPlan(ctx, request, audit.ActorFromContext(ctx))
	if err != nil {
		return "", err
	}
	return marshalInspectionResult(result)
}

func (t *Toolset) newChangeService(
	rancherClient *rancherapi.Client,
	steveClient *steve.Client,
) (*opsservice.ChangeService, error) {
	if t.Plans == nil {
		t.Plans = opsservice.NewPlanStore(t.Config.PlanTTL)
	}
	return opsservice.NewChangeService(rancherClient, steveClient, t.Policy, t.Plans, t.Config)
}

func parseChangePlanRequest(params map[string]interface{}) (opsservice.ChangePlanRequest, error) {
	clusterID, err := paramutil.ExtractRequiredString(params, "cluster_id")
	if err != nil {
		return opsservice.ChangePlanRequest{}, err
	}
	kind, err := paramutil.ExtractRequiredString(params, "kind")
	if err != nil {
		return opsservice.ChangePlanRequest{}, err
	}
	namespace, err := paramutil.ExtractRequiredString(params, paramutil.ParamNamespace)
	if err != nil {
		return opsservice.ChangePlanRequest{}, err
	}
	name, err := paramutil.ExtractRequiredString(params, paramutil.ParamName)
	if err != nil {
		return opsservice.ChangePlanRequest{}, err
	}
	operations, err := extractPatchOperations(params)
	if err != nil {
		return opsservice.ChangePlanRequest{}, err
	}
	return opsservice.ChangePlanRequest{
		ClusterID:  clusterID,
		Kind:       kind,
		APIVersion: paramutil.ExtractOptionalStringWithDefault(params, "api_version", "apps/v1"),
		Namespace:  namespace,
		Name:       name,
		Patch:      operations,
	}, nil
}

func parseChangeApplyRequest(params map[string]interface{}) (opsservice.ChangeApplyRequest, error) {
	planID, err := paramutil.ExtractRequiredString(params, "plan_id")
	if err != nil {
		return opsservice.ChangeApplyRequest{}, err
	}
	confirmation, err := paramutil.ExtractRequiredString(params, "confirmation")
	if err != nil {
		return opsservice.ChangeApplyRequest{}, err
	}
	version, err := paramutil.ExtractRequiredString(params, "expected_resource_version")
	if err != nil {
		return opsservice.ChangeApplyRequest{}, err
	}
	return opsservice.ChangeApplyRequest{
		PlanID:                  planID,
		Confirmation:            confirmation,
		ExpectedResourceVersion: version,
	}, nil
}

func extractPatchOperations(params map[string]interface{}) ([]opsservice.PatchOperation, error) {
	raw, exists := params["patch"]
	if !exists {
		return nil, errors.New("patch is required")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encode patch: %w", err)
	}
	var operations []opsservice.PatchOperation
	if err := json.Unmarshal(encoded, &operations); err != nil {
		return nil, fmt.Errorf("patch must be a valid RFC 6902 array: %w", err)
	}
	if len(operations) == 0 {
		return nil, errors.New("patch must not be empty")
	}
	for index, operation := range operations {
		if strings.TrimSpace(operation.Op) == "" || strings.TrimSpace(operation.Path) == "" {
			return nil, fmt.Errorf("patch[%d] requires op and path", index)
		}
	}
	return operations, nil
}
