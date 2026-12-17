package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/rancher/norman/types"

	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
	"github.com/futuretea/rancher-mcp-server/pkg/core/config"
)

func TestOpsNamespaceSearch_EndToEndClassificationAndAudit(t *testing.T) {
	t.Parallel()
	var authMu sync.Mutex
	var authHeaders []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		authMu.Unlock()
		switch r.URL.Path {
		case "/v3", "/v3/schemas":
			w.Header().Set("X-API-Schemas", "http://"+r.Host+"/v3/schemas")
			_ = json.NewEncoder(w).Encode(types.SchemaCollection{Data: []types.Schema{{
				ID:      "cluster",
				Type:    "/meta/schemas/schema",
				Version: types.APIVersion{Path: "/v3", Version: "v3"},
			}}})
		case "/v3/clusters":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"id": "c-a", "name": "alpha", "state": "active"},
				map[string]any{"id": "c-b", "name": "bravo", "state": "active"},
				map[string]any{"id": "c-c", "name": "charlie", "state": "active"},
			}})
		case "/v3/clusters/c-a/namespaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"id": "aiart-release", "name": "aiart-release", "projectId": "p-123", "state": "active"},
			}})
		case "/v3/clusters/c-b/namespaces":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "access denied"})
		case "/v3/clusters/c-c/namespaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	mcpServer, err := NewServer(Configuration{StaticConfig: &config.StaticConfig{
		RancherServerURL: server.URL,
		RancherToken:     "fixture-token",
		Toolsets:         []string{"ops"},
		ReadOnly:         true,
		MultiCluster: config.MultiClusterConfig{
			MaxConcurrency:    3,
			PerClusterTimeout: time.Second,
			FanoutTimeout:     2 * time.Second,
		},
		Audit: config.AuditConfig{Enabled: true, Path: auditPath},
	}})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	t.Cleanup(mcpServer.Close)

	client := newServerInProcessClient(t, mcpServer)
	result, err := client.CallTool(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{
		Name: "ops_namespace_search",
		Arguments: map[string]interface{}{
			"name":     "aiart-release",
			"clusters": []interface{}{"c-a", "c-b", "c-c"},
		},
	}})
	if err != nil {
		t.Fatalf("CallTool() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("CallTool() returned error: %#v", result.Content)
	}
	text, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("content = %T", result.Content[0])
	}
	var searchResult opsservice.NamespaceSearchResult
	if err := json.Unmarshal([]byte(text.Text), &searchResult); err != nil {
		t.Fatalf("decode result: %v\n%s", err, text.Text)
	}
	if searchResult.Summary.Found != 1 || searchResult.Summary.Forbidden != 1 || searchResult.Summary.NotFound != 1 {
		t.Fatalf("summary = %#v", searchResult.Summary)
	}
	if len(searchResult.Issues) != 1 || searchResult.Issues[0].Status != opsservice.StatusForbidden {
		t.Fatalf("issues = %#v", searchResult.Issues)
	}

	authMu.Lock()
	defer authMu.Unlock()
	if len(authHeaders) == 0 {
		t.Fatal("expected Rancher API requests")
	}
	for _, header := range authHeaders {
		if header != "Bearer fixture-token" {
			t.Fatalf("Authorization = %q, want fixture bearer token", header)
		}
	}

	auditData, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if !strings.Contains(string(auditData), "ops_namespace_search") {
		t.Fatalf("audit log missing tool name: %s", auditData)
	}
	if strings.Contains(string(auditData), "fixture-token") {
		t.Fatal("audit log contains Rancher token")
	}
}

func TestOpsNamespaceSearch_NotRegisteredWithoutRancher(t *testing.T) {
	t.Parallel()
	server, err := NewServer(Configuration{StaticConfig: &config.StaticConfig{
		Toolsets: []string{"ops"},
	}})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	t.Cleanup(server.Close)
	for _, name := range server.GetEnabledTools() {
		if name == "ops_namespace_search" {
			t.Fatal("ops_namespace_search must not be registered without Rancher configuration")
		}
	}
}
