package mcp

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/rancher/norman/types"

	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	"github.com/futuretea/rancher-mcp-server/pkg/core/config"
)

func TestOpsInspectionTools_EndToEndWithCustomCA(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v3" || r.URL.Path == "/v3/schemas":
			w.Header().Set("X-API-Schemas", "https://"+r.Host+"/v3/schemas")
			_ = json.NewEncoder(w).Encode(types.SchemaCollection{Data: []types.Schema{{
				ID:      "cluster",
				Type:    "/meta/schemas/schema",
				Version: types.APIVersion{Path: "/v3", Version: "v3"},
			}}})
		case r.URL.Path == "/v3/clusters":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"id": "c-a", "name": "alpha", "state": "active"},
				map[string]any{"id": "c-b", "name": "bravo", "state": "active"},
			}})
		case strings.HasSuffix(r.URL.Path, "/deployments"):
			image := "registry.example.com/team/app:1.25"
			if strings.Contains(r.URL.Path, "/c-b/") {
				image = "registry.example.com/team/app:1.26"
			}
			writeWorkloadList(w, "Deployment", "DeploymentList", "app", image)
		case strings.HasSuffix(r.URL.Path, "/statefulsets"):
			if strings.Contains(r.URL.Path, "/c-b/") {
				writeForbiddenStatus(w)
				return
			}
			writeWorkloadList(w, "StatefulSet", "StatefulSetList", "", "")
		case strings.HasSuffix(r.URL.Path, "/daemonsets"):
			writeWorkloadList(w, "DaemonSet", "DaemonSetList", "", "")
		case strings.Contains(r.URL.Path, "/metrics.k8s.io/") && strings.HasSuffix(r.URL.Path, "/pods"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "metrics.k8s.io/v1beta1",
				"kind":       "PodMetricsList",
				"metadata":   map[string]any{"resourceVersion": "1"},
				"items": []any{map[string]any{
					"metadata": map[string]any{"name": "app-pod", "namespace": "aiart-release"},
					"containers": []any{map[string]any{
						"name":  "app",
						"usage": map[string]any{"cpu": "50m", "memory": "64Mi"},
					}},
				}},
			})
		case strings.HasSuffix(r.URL.Path, "/pods"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "v1",
				"kind":       "PodList",
				"metadata":   map[string]any{"resourceVersion": "1"},
				"items": []any{map[string]any{
					"apiVersion": "v1",
					"kind":       "Pod",
					"metadata": map[string]any{
						"name":      "app-pod",
						"namespace": "aiart-release",
						"labels":    map[string]any{"app": "example"},
					},
					"spec": map[string]any{"containers": []any{map[string]any{
						"name":  "app",
						"image": "app:1.25",
						"resources": map[string]any{
							"requests": map[string]any{"cpu": "100m", "memory": "128Mi"},
							"limits":   map[string]any{"cpu": "500m", "memory": "256Mi"},
						},
					}}},
				}},
			})
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "application/json")
			items := []any{}
			if strings.Contains(r.URL.Path, "/c-a/") {
				items = append(items, map[string]any{
					"type":          "Warning",
					"reason":        "Unhealthy",
					"message":       "readiness probe failed",
					"count":         3,
					"lastTimestamp": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
					"involvedObject": map[string]any{
						"kind": "Deployment",
						"name": "app",
					},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind":       "EventList",
				"apiVersion": "v1",
				"metadata":   map[string]any{"resourceVersion": "1"},
				"items":      items,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatalf("write CA: %v", err)
	}

	mcpServer, err := NewServer(Configuration{StaticConfig: &config.StaticConfig{
		RancherServerURL:   server.URL,
		RancherToken:       "fixture-token",
		RancherCAFile:      caPath,
		RancherTLSInsecure: false,
		Toolsets:           []string{"ops"},
		ReadOnly:           true,
		MultiCluster: config.MultiClusterConfig{
			MaxConcurrency:    2,
			PerClusterTimeout: 2 * time.Second,
			FanoutTimeout:     5 * time.Second,
		},
	}})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	t.Cleanup(mcpServer.Close)
	client := newServerInProcessClient(t, mcpServer)

	health := callOpsTool(t, client, "ops_workload_health", map[string]any{
		"namespace": "aiart-release",
		"clusters":  []any{"c-a", "c-b"},
	})
	var healthResult opsservice.WorkloadHealthResult
	if err := json.Unmarshal([]byte(health), &healthResult); err != nil {
		t.Fatalf("decode health result: %v\n%s", err, health)
	}
	if healthResult.Summary.TotalWorkloads != 2 ||
		healthResult.Summary.Healthy != 2 ||
		healthResult.Summary.Forbidden != 1 ||
		healthResult.Summary.Warnings != 1 {
		t.Fatalf("health summary = %#v issues=%#v warnings=%#v", healthResult.Summary, healthResult.Issues, healthResult.Warnings)
	}

	inventory := callOpsTool(t, client, "ops_image_inventory", map[string]any{
		"namespace": "aiart-release",
		"clusters":  []any{"c-a", "c-b"},
	})
	var inventoryResult opsservice.ImageInventoryResult
	if err := json.Unmarshal([]byte(inventory), &inventoryResult); err != nil {
		t.Fatalf("decode image inventory: %v\n%s", err, inventory)
	}
	if inventoryResult.Summary.TotalImages != 2 ||
		inventoryResult.Summary.Inconsistencies != 1 ||
		inventoryResult.Summary.Forbidden != 1 {
		t.Fatalf("inventory summary = %#v", inventoryResult.Summary)
	}

	summaryText := callOpsTool(t, client, "ops_resource_summary", map[string]any{
		"namespace":       "aiart-release",
		"clusters":        []any{"c-a", "c-b"},
		"include_metrics": true,
	})
	var summaryResult opsservice.ResourceSummaryResult
	if err := json.Unmarshal([]byte(summaryText), &summaryResult); err != nil {
		t.Fatalf("decode resource summary: %v\n%s", err, summaryText)
	}
	if summaryResult.Summary.TotalPods != 2 || summaryResult.Summary.Groups != 2 ||
		len(summaryResult.Items) != 2 || summaryResult.Items[0].CPURequestMilli != 100 ||
		summaryResult.Items[0].CPUUsageMilli != 50 || !summaryResult.Items[0].MetricsAvailable {
		t.Fatalf("resource summary = %#v", summaryResult)
	}
}

func TestOpsChangeApply_OnlyRegisteredWhenWriteEnabled(t *testing.T) {
	t.Parallel()
	base := config.StaticConfig{
		RancherServerURL: "https://rancher.example.test",
		RancherToken:     "fixture-token",
		Toolsets:         []string{"ops"},
		ReadOnly:         true,
	}
	readOnly, err := NewServer(Configuration{StaticConfig: &base})
	if err != nil {
		t.Fatalf("NewServer(read-only) error = %v", err)
	}
	t.Cleanup(readOnly.Close)
	if !containsTool(readOnly.GetEnabledTools(), "ops_change_plan") {
		t.Fatal("ops_change_plan should be registered in read-only mode")
	}
	if containsTool(readOnly.GetEnabledTools(), "ops_change_apply") {
		t.Fatal("ops_change_apply must not be registered in read-only mode")
	}

	writableConfig := base
	writableConfig.ReadOnly = false
	writable, err := NewServer(Configuration{StaticConfig: &writableConfig})
	if err != nil {
		t.Fatalf("NewServer(write-enabled) error = %v", err)
	}
	t.Cleanup(writable.Close)
	if !containsTool(writable.GetEnabledTools(), "ops_change_apply") {
		t.Fatal("ops_change_apply should be registered when read_only=false")
	}
}

func containsTool(tools []string, target string) bool {
	for _, tool := range tools {
		if tool == target {
			return true
		}
	}
	return false
}

func callOpsTool(t *testing.T, client interface {
	CallTool(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)
}, name string, arguments map[string]any) string {
	t.Helper()
	result, err := client.CallTool(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{
		Name:      name,
		Arguments: arguments,
	}})
	if err != nil {
		t.Fatalf("CallTool(%s) error = %v", name, err)
	}
	if result.IsError {
		t.Fatalf("CallTool(%s) returned error: %#v", name, result.Content)
	}
	text, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("CallTool(%s) content = %T", name, result.Content[0])
	}
	return text.Text
}

func writeWorkloadList(w http.ResponseWriter, kind, listKind, name, image string) {
	items := []any{}
	if name != "" {
		items = append(items, map[string]any{
			"apiVersion": "apps/v1",
			"kind":       kind,
			"metadata": map[string]any{
				"name":              name,
				"namespace":         "aiart-release",
				"creationTimestamp": time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			},
			"spec": map[string]any{
				"template": map[string]any{
					"spec": map[string]any{
						"containers": []any{map[string]any{"name": "app", "image": image}},
					},
				},
			},
			"status": map[string]any{
				"replicas":            2,
				"readyReplicas":       2,
				"updatedReplicas":     2,
				"unavailableReplicas": 0,
			},
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"apiVersion": "apps/v1",
		"kind":       listKind,
		"metadata":   map[string]any{"resourceVersion": "1"},
		"items":      items,
	})
}

func writeForbiddenStatus(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"kind":       "Status",
		"apiVersion": "v1",
		"status":     "Failure",
		"message":    "deployments.apps is forbidden",
		"reason":     "Forbidden",
		"code":       http.StatusForbidden,
	})
}
