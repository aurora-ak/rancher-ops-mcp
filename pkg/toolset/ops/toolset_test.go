package ops

import (
	"testing"

	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	"github.com/futuretea/rancher-mcp-server/internal/policy"
	"github.com/futuretea/rancher-mcp-server/pkg/toolset"
)

func TestGetTools_NamespaceSearchContract(t *testing.T) {
	t.Parallel()
	toolset := &Toolset{
		Config: opsservice.Config{MaxConcurrency: 4, FanoutTimeout: 12_000_000_000},
		Policy: policy.New(policy.Config{ReadOnly: true}),
	}
	tools := toolset.GetTools(nil)
	if len(tools) != 7 {
		t.Fatalf("tools = %d, want 7", len(tools))
	}
	tool := tools[0]
	if tool.Tool.Name != "ops_namespace_search" {
		t.Fatalf("tool name = %q", tool.Tool.Name)
	}
	if tool.Annotations.ReadOnlyHint == nil || !*tool.Annotations.ReadOnlyHint {
		t.Fatal("ops_namespace_search must be marked read-only")
	}
	if tool.Annotations.RequiresRancher == nil || !*tool.Annotations.RequiresRancher {
		t.Fatal("ops_namespace_search must require Rancher")
	}
	if len(tool.Tool.InputSchema.Required) != 1 || tool.Tool.InputSchema.Required[0] != "name" {
		t.Fatalf("required fields = %#v", tool.Tool.InputSchema.Required)
	}
	assertOpsToolContract(t, tools[1], "ops_workload_health", "namespace")
	assertOpsToolContract(t, tools[2], "ops_image_inventory", "namespace")
	assertOpsToolContract(t, tools[3], "ops_resource_summary", "namespace")
	assertOpsToolContract(t, tools[4], "ops_domain_route", "domain")
	assertConfigLookupToolContract(t, tools[5])
	if tools[6].Tool.Name != "ops_change_plan" {
		t.Fatalf("plan tool = %q", tools[6].Tool.Name)
	}
	if tools[6].Annotations.ReadOnlyHint == nil || !*tools[6].Annotations.ReadOnlyHint {
		t.Fatal("ops_change_plan must be read-only")
	}
}

func assertOpsToolContract(t *testing.T, tool toolset.ServerTool, name, required string) {
	t.Helper()
	if tool.Tool.Name != name {
		t.Fatalf("tool name = %q, want %q", tool.Tool.Name, name)
	}
	if tool.Annotations.ReadOnlyHint == nil || !*tool.Annotations.ReadOnlyHint {
		t.Fatalf("%s must be read-only", name)
	}
	if tool.Annotations.RequiresRancher == nil || !*tool.Annotations.RequiresRancher {
		t.Fatalf("%s must require Rancher", name)
	}
	if tool.Annotations.RequiresKubernetes == nil || !*tool.Annotations.RequiresKubernetes {
		t.Fatalf("%s must require Kubernetes", name)
	}
	if len(tool.Tool.InputSchema.Required) != 1 || tool.Tool.InputSchema.Required[0] != required {
		t.Fatalf("%s required fields = %#v", name, tool.Tool.InputSchema.Required)
	}
}

func assertConfigLookupToolContract(t *testing.T, tool toolset.ServerTool) {
	t.Helper()
	if tool.Tool.Name != "ops_config_lookup" {
		t.Fatalf("tool name = %q, want ops_config_lookup", tool.Tool.Name)
	}
	if tool.Annotations.ReadOnlyHint == nil || !*tool.Annotations.ReadOnlyHint {
		t.Fatal("ops_config_lookup must be read-only")
	}
	if tool.Annotations.RequiresRancher == nil || !*tool.Annotations.RequiresRancher {
		t.Fatal("ops_config_lookup must require Rancher")
	}
	if tool.Annotations.RequiresKubernetes == nil || !*tool.Annotations.RequiresKubernetes {
		t.Fatal("ops_config_lookup must require Kubernetes")
	}
	required := tool.Tool.InputSchema.Required
	if len(required) != 2 || required[0] != "workload" || required[1] != "key" {
		t.Fatalf("ops_config_lookup required fields = %#v", required)
	}
}

func TestParseNamespaceSearchRequest(t *testing.T) {
	t.Parallel()
	request, err := parseNamespaceSearchRequest(map[string]interface{}{
		"name":             "aiart-release",
		"clusters":         []interface{}{"c-a", "c-b"},
		"include_inactive": true,
		"fresh":            true,
		"max_concurrency":  float64(3),
		"timeout_seconds":  float64(9),
	}, opsservice.Config{MaxConcurrency: 8})
	if err != nil {
		t.Fatalf("parseNamespaceSearchRequest() error = %v", err)
	}
	if request.Name != "aiart-release" || len(request.Clusters) != 2 || !request.IncludeInactive || !request.Fresh {
		t.Fatalf("request = %#v", request)
	}
	if request.MaxConcurrency != 3 || request.Timeout.Seconds() != 9 {
		t.Fatalf("request limits = %#v", request)
	}
}

func TestParseNamespaceSearchRequest_RejectsNonStringCluster(t *testing.T) {
	t.Parallel()
	_, err := parseNamespaceSearchRequest(map[string]interface{}{
		"name":     "aiart-release",
		"clusters": []interface{}{"c-a", 42.0},
	}, opsservice.Config{MaxConcurrency: 8})
	if err == nil {
		t.Fatal("expected non-string cluster ID to be rejected")
	}
}

func TestParseWorkloadHealthRequest(t *testing.T) {
	t.Parallel()
	request, err := parseWorkloadHealthRequest(map[string]interface{}{
		"namespace":       "aiart-release",
		"clusters":        []interface{}{"c-a"},
		"kinds":           []interface{}{"deployment", "statefulset"},
		"label_selector":  "app=example",
		"max_concurrency": float64(2),
		"timeout_seconds": float64(4),
	}, opsservice.Config{MaxConcurrency: 8})
	if err != nil {
		t.Fatalf("parseWorkloadHealthRequest() error = %v", err)
	}
	if request.Namespace != "aiart-release" || len(request.Clusters) != 1 ||
		len(request.Kinds) != 2 || request.LabelSelector != "app=example" {
		t.Fatalf("request = %#v", request)
	}
	if request.MaxConcurrency != 2 || request.Timeout != 4_000_000_000 {
		t.Fatalf("request limits = %#v", request)
	}
}

func TestParseImageInventoryRequest(t *testing.T) {
	t.Parallel()
	request, err := parseImageInventoryRequest(map[string]interface{}{
		"namespace":      "aiart-release",
		"workload_name":  "example",
		"label_selector": "app=example",
	}, opsservice.Config{MaxConcurrency: 8})
	if err != nil {
		t.Fatalf("parseImageInventoryRequest() error = %v", err)
	}
	if request.Namespace != "aiart-release" || request.WorkloadName != "example" ||
		request.LabelSelector != "app=example" || request.MaxConcurrency != 8 {
		t.Fatalf("request = %#v", request)
	}
}

func TestParseResourceSummaryRequest(t *testing.T) {
	t.Parallel()
	request, err := parseResourceSummaryRequest(map[string]interface{}{
		"namespace":       "aiart-release",
		"group_by":        "label",
		"group_by_key":    "app",
		"include_metrics": true,
	}, opsservice.Config{MaxConcurrency: 8})
	if err != nil {
		t.Fatalf("parseResourceSummaryRequest() error = %v", err)
	}
	if request.Namespace != "aiart-release" || request.GroupBy != "label" ||
		request.GroupByKey != "app" || !request.IncludeMetrics {
		t.Fatalf("request = %#v", request)
	}
}

func TestParseDomainRouteRequest(t *testing.T) {
	t.Parallel()
	request, err := parseDomainRouteRequest(map[string]interface{}{
		"domain":           "https://moreshort.seaart.ai/path",
		"namespace":        "aiart-release",
		"clusters":         []interface{}{"c-a"},
		"include_inactive": true,
		"fresh":            true,
		"max_concurrency":  float64(2),
		"timeout_seconds":  float64(6),
	}, opsservice.Config{MaxConcurrency: 8})
	if err != nil {
		t.Fatalf("parseDomainRouteRequest() error = %v", err)
	}
	if request.Domain != "https://moreshort.seaart.ai/path" ||
		request.Namespace != "aiart-release" ||
		len(request.Clusters) != 1 ||
		!request.IncludeInactive || !request.Fresh {
		t.Fatalf("request = %#v", request)
	}
	if request.MaxConcurrency != 2 || request.Timeout != 6_000_000_000 {
		t.Fatalf("request limits = %#v", request)
	}
}

func TestParseConfigLookupRequest(t *testing.T) {
	t.Parallel()
	request, err := parseConfigLookupRequest(map[string]interface{}{
		"workload":              "aiart-api",
		"key":                   "internalHost.searchSvc",
		"namespace":             "aiart-release",
		"clusters":              []interface{}{"c-a"},
		"include_secret_values": true,
		"max_concurrency":       float64(2),
		"timeout_seconds":       float64(6),
	}, opsservice.Config{MaxConcurrency: 8})
	if err != nil {
		t.Fatalf("parseConfigLookupRequest() error = %v", err)
	}
	if request.Workload != "aiart-api" || request.Key != "internalHost.searchSvc" ||
		request.Namespace != "aiart-release" || len(request.Clusters) != 1 ||
		!request.IncludeSecretValues {
		t.Fatalf("request = %#v", request)
	}
	if request.MaxConcurrency != 2 || request.Timeout != 6_000_000_000 {
		t.Fatalf("request limits = %#v", request)
	}
}
