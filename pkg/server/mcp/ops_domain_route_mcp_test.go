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

func TestOpsDomainRoute_EndToEndWithCustomCA(t *testing.T) {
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
		case strings.Contains(r.URL.Path, "/c-a/") && strings.HasSuffix(r.URL.Path, "/ingresses"):
			writeDomainIngressList(w)
		case strings.Contains(r.URL.Path, "/c-b/") && strings.HasSuffix(r.URL.Path, "/ingresses"):
			writeForbiddenStatus(w)
		case strings.HasSuffix(r.URL.Path, "/namespaces/aiart-release/services"):
			writeDomainServiceList(w)
		case strings.HasSuffix(r.URL.Path, "/namespaces/aiart-release/deployments"):
			writeDomainWorkloadList(w, "Deployment", "DeploymentList", "moreshort-web")
		case strings.HasSuffix(r.URL.Path, "/namespaces/aiart-release/statefulsets"):
			writeDomainWorkloadList(w, "StatefulSet", "StatefulSetList", "")
		case strings.HasSuffix(r.URL.Path, "/namespaces/aiart-release/daemonsets"):
			writeDomainWorkloadList(w, "DaemonSet", "DaemonSetList", "")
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
	if !containsTool(mcpServer.GetEnabledTools(), "ops_domain_route") {
		t.Fatal("ops_domain_route should be registered in read-only mode")
	}

	client := newServerInProcessClient(t, mcpServer)
	text := callOpsTool(t, client, "ops_domain_route", map[string]any{
		"domain": "https://moreshort.seaart.ai/path",
	})
	var result opsservice.DomainRouteResult
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode domain route result: %v\n%s", err, text)
	}
	if result.Host != "moreshort.seaart.ai" || result.Summary.Matches != 1 ||
		result.Summary.ScannedClusters != 1 || result.Summary.Forbidden != 1 {
		t.Fatalf("summary = %#v matches=%#v", result.Summary, result.Matches)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %#v", result.Matches)
	}
	match := result.Matches[0]
	if match.ClusterID != "c-a" || match.Namespace != "aiart-release" ||
		match.IngressName != "moreshort" || match.BackendService != "moreshort-web" ||
		match.Service == nil || len(match.Workloads) != 1 ||
		match.Workloads[0].Name != "moreshort-web" {
		t.Fatalf("match = %#v", match)
	}
	if len(result.Issues) != 1 || result.Issues[0].Status != opsservice.StatusForbidden {
		t.Fatalf("issues = %#v", result.Issues)
	}

	auditData, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if !strings.Contains(string(auditData), "ops_domain_route") {
		t.Fatalf("audit log missing tool name: %s", auditData)
	}
	if strings.Contains(string(auditData), "fixture-token") {
		t.Fatal("audit log contains Rancher token")
	}
}

func writeDomainIngressList(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "IngressList",
		"metadata":   map[string]any{"resourceVersion": "1"},
		"items": []any{map[string]any{
			"apiVersion": "networking.k8s.io/v1",
			"kind":       "Ingress",
			"metadata": map[string]any{
				"name":      "moreshort",
				"namespace": "aiart-release",
			},
			"spec": map[string]any{
				"ingressClassName": "nginx",
				"rules": []any{map[string]any{
					"host": "moreshort.seaart.ai",
					"http": map[string]any{"paths": []any{map[string]any{
						"path":     "/",
						"pathType": "Prefix",
						"backend": map[string]any{
							"service": map[string]any{
								"name": "moreshort-web",
								"port": map[string]any{"number": 80},
							},
						},
					}}},
				}},
			},
		}},
	})
}

func writeDomainServiceList(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"apiVersion": "v1",
		"kind":       "ServiceList",
		"metadata":   map[string]any{"resourceVersion": "1"},
		"items": []any{map[string]any{
			"apiVersion": "v1",
			"kind":       "Service",
			"metadata": map[string]any{
				"name":      "moreshort-web",
				"namespace": "aiart-release",
			},
			"spec": map[string]any{
				"type":      "ClusterIP",
				"clusterIP": "10.43.1.20",
				"selector":  map[string]any{"app": "moreshort-web"},
				"ports": []any{map[string]any{
					"name":       "http",
					"port":       80,
					"targetPort": 8080,
					"protocol":   "TCP",
				}},
			},
		}},
	})
}

func writeDomainWorkloadList(w http.ResponseWriter, kind, listKind, name string) {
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
					"metadata": map[string]any{"labels": map[string]any{"app": "moreshort-web"}},
					"spec": map[string]any{
						"containers": []any{map[string]any{
							"name":  "app",
							"image": "registry.example.com/seaart/moreshort-web:1.2.3",
						}},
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
