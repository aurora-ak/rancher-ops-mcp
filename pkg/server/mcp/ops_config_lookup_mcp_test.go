package mcp

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rancher/norman/types"

	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	"github.com/futuretea/rancher-mcp-server/pkg/core/config"
)

func TestOpsConfigLookup_EndToEndWithCustomCA(t *testing.T) {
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
		case strings.HasSuffix(r.URL.Path, "/c-a/apis/apps/v1/deployments"):
			writeConfigLookupDeploymentList(w)
		case strings.HasSuffix(r.URL.Path, "/c-a/apis/apps/v1/statefulsets"):
			writeConfigLookupWorkloadList(w, "apps/v1", "StatefulSetList", nil)
		case strings.HasSuffix(r.URL.Path, "/c-a/apis/apps/v1/daemonsets"):
			writeConfigLookupWorkloadList(w, "apps/v1", "DaemonSetList", nil)
		case strings.HasSuffix(r.URL.Path, "/c-a/api/v1/namespaces/aiart-release/configmaps/aiart-api-config"):
			writeConfigLookupConfigMap(w)
		case strings.HasSuffix(r.URL.Path, "/c-b/apis/apps/v1/deployments"):
			writeForbiddenStatus(w)
		case strings.HasSuffix(r.URL.Path, "/c-b/apis/apps/v1/statefulsets"):
			writeConfigLookupWorkloadList(w, "apps/v1", "StatefulSetList", nil)
		case strings.HasSuffix(r.URL.Path, "/c-b/apis/apps/v1/daemonsets"):
			writeConfigLookupWorkloadList(w, "apps/v1", "DaemonSetList", nil)
		case strings.HasSuffix(r.URL.Path, "/c-b/api/v1/services"):
			writeConfigLookupWorkloadList(w, "v1", "ServiceList", nil)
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
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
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
		Audit: config.AuditConfig{Enabled: true, Path: auditPath},
	}})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	t.Cleanup(mcpServer.Close)
	if !containsTool(mcpServer.GetEnabledTools(), "ops_config_lookup") {
		t.Fatal("ops_config_lookup should be registered in read-only mode")
	}

	client := newServerInProcessClient(t, mcpServer)
	text := callOpsTool(t, client, "ops_config_lookup", map[string]any{
		"workload": "aiart-api",
		"key":      "internalHost.searchSvc",
	})
	var result opsservice.ConfigLookupResult
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode config lookup result: %v\n%s", err, text)
	}
	if result.Workload != "aiart-api" || result.Key != "internalHost.searchSvc" ||
		result.Summary.WorkloadsMatched != 1 || result.Summary.ValuesFound != 1 ||
		result.Summary.ConfigMapsChecked != 1 || result.Summary.Forbidden != 1 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %#v", result.Matches)
	}
	match := result.Matches[0]
	if match.ClusterID != "c-a" || match.Namespace != "aiart-release" ||
		match.WorkloadKind != "Deployment" || match.WorkloadName != "aiart-api" ||
		len(match.Sources) != 1 {
		t.Fatalf("match = %#v", match)
	}
	source := match.Sources[0]
	if source.SourceType != "configmap" || source.Name != "aiart-api-config" ||
		source.Key != "application.yaml" || source.Value != "http://search.aiart.svc:8080" ||
		source.MatchedBy != "content_path" {
		t.Fatalf("source = %#v", source)
	}

	auditData, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if !strings.Contains(string(auditData), "ops_config_lookup") {
		t.Fatalf("audit log missing tool name: %s", auditData)
	}
	if strings.Contains(string(auditData), "fixture-token") {
		t.Fatal("audit log contains Rancher token")
	}
}

func writeConfigLookupDeploymentList(w http.ResponseWriter) {
	writeConfigLookupWorkloadList(w, "apps/v1", "DeploymentList", []any{map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":      "aiart-api",
			"namespace": "aiart-release",
		},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "aiart-api"}},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name": "app",
						"envFrom": []any{map[string]any{
							"configMapRef": map[string]any{"name": "aiart-api-config"},
						}},
					}},
				},
			},
		},
	}})
}

func writeConfigLookupConfigMap(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name":      "aiart-api-config",
			"namespace": "aiart-release",
		},
		"data": map[string]any{
			"application.yaml": "internalHost:\n  searchSvc: http://search.aiart.svc:8080\n",
		},
	})
}

func writeConfigLookupWorkloadList(w http.ResponseWriter, apiVersion, listKind string, items []any) {
	if items == nil {
		items = []any{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"apiVersion": apiVersion,
		"kind":       listKind,
		"metadata":   map[string]any{"resourceVersion": "1"},
		"items":      items,
	})
}
