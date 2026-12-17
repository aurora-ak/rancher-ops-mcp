package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/rancher/norman/types"

	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	"github.com/futuretea/rancher-mcp-server/pkg/core/config"
)

func TestOpsChangePlanAndApply_EndToEnd(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	resourceVersion := "10"
	replicas := int64(2)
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
			}})
		case r.URL.Path == "/k8s/clusters/c-a/apis/apps/v1/namespaces/aiart-release/deployments/app" && r.Method == http.MethodGet:
			mu.Lock()
			object := deploymentChangeResponse(resourceVersion, replicas)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(object)
		case r.URL.Path == "/k8s/clusters/c-a/apis/apps/v1/namespaces/aiart-release/deployments/app" && r.Method == http.MethodPatch:
			var patch []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			for _, operation := range patch {
				if operation["op"] == "replace" && operation["path"] == "/spec/replicas" {
					replicas = int64(operation["value"].(float64))
				}
			}
			resourceVersion = "11"
			object := deploymentChangeResponse(resourceVersion, replicas)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(object)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	mcpServer, err := NewServer(Configuration{StaticConfig: &config.StaticConfig{
		RancherServerURL:   server.URL,
		RancherToken:       "fixture-token",
		RancherTLSInsecure: true,
		Toolsets:           []string{"ops"},
		ReadOnly:           false,
	}})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	t.Cleanup(mcpServer.Close)
	client := newServerInProcessClient(t, mcpServer)

	planText := callOpsTool(t, client, "ops_change_plan", map[string]any{
		"cluster_id": "c-a",
		"kind":       "deployment",
		"namespace":  "aiart-release",
		"name":       "app",
		"patch": []any{
			map[string]any{"op": "replace", "path": "/spec/replicas", "value": 3},
		},
	})
	var plan opsservice.ChangePlanResult
	if err := json.Unmarshal([]byte(planText), &plan); err != nil {
		t.Fatalf("decode plan: %v\n%s", err, planText)
	}
	if plan.Status != "planned" || plan.ResourceVersion != "10" || plan.Risk != "medium" {
		t.Fatalf("plan = %#v", plan)
	}

	applyText := callOpsTool(t, client, "ops_change_apply", map[string]any{
		"plan_id":                   plan.PlanID,
		"confirmation":              "APPLY " + plan.PlanID,
		"expected_resource_version": plan.ResourceVersion,
	})
	var applied opsservice.ChangeApplyResult
	if err := json.Unmarshal([]byte(applyText), &applied); err != nil {
		t.Fatalf("decode apply: %v\n%s", err, applyText)
	}
	if applied.Status != "applied_and_verified" || applied.NewResourceVersion != "11" {
		t.Fatalf("applied = %#v", applied)
	}
	mu.Lock()
	defer mu.Unlock()
	if replicas != 3 {
		t.Fatalf("server replicas = %d, want 3", replicas)
	}
}

func deploymentChangeResponse(resourceVersion string, replicas int64) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "app",
			"namespace":       "aiart-release",
			"resourceVersion": resourceVersion,
		},
		"spec": map[string]any{
			"replicas": replicas,
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{"name": "app", "image": "nginx:1.25"}},
				},
			},
		},
		"status": map[string]any{"replicas": replicas, "readyReplicas": replicas},
	}
}
