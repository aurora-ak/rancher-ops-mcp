package mcp

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
)

func TestPrometheusMetrics_Render(t *testing.T) {
	t.Parallel()
	metrics := NewPrometheusMetrics()
	metrics.RecordTool("ops_namespace_search", "read", "success", 20*time.Millisecond)
	metrics.RecordTool("ops_namespace_search", "read", "success", 200*time.Millisecond)
	metrics.RecordTool("ops_change_apply", "write", "error", time.Second)
	metrics.RecordClusterResult(opsservice.StatusForbidden)
	metrics.RecordClusterResult(opsservice.StatusNotFound)
	metrics.RecordClusterResult(opsservice.StatusTimeout)
	metrics.RecordPolicyDenial()
	metrics.SetActiveClusters(20)

	rendered := metrics.Render()
	for _, expected := range []string{
		`rancher_ops_mcp_tool_calls_total{tool="ops_namespace_search",operation="read",result="success"} 2`,
		`rancher_ops_mcp_tool_calls_total{tool="ops_change_apply",operation="write",result="error"} 1`,
		`rancher_ops_mcp_tool_duration_seconds_bucket{tool="ops_namespace_search",operation="read",le="0.025"} 1`,
		`rancher_ops_mcp_tool_duration_seconds_bucket{tool="ops_namespace_search",operation="read",le="0.25"} 2`,
		`rancher_ops_mcp_tool_duration_seconds_bucket{tool="ops_namespace_search",operation="read",le="+Inf"} 2`,
		`rancher_ops_mcp_cluster_request_errors_total{status="forbidden"} 1`,
		`rancher_ops_mcp_cluster_request_errors_total{status="timeout"} 1`,
		`rancher_ops_mcp_policy_denials_total 1`,
		`rancher_ops_mcp_active_clusters 20`,
	} {
		if !strings.Contains(rendered, expected) {
			t.Errorf("metrics output missing %q\n%s", expected, rendered)
		}
	}
	if strings.Contains(rendered, `status="not_found"`) {
		t.Fatalf("not_found should not be counted as an error metric\n%s", rendered)
	}
}

func TestPrometheusMetrics_Handler(t *testing.T) {
	t.Parallel()
	metrics := NewPrometheusMetrics()
	metrics.SetActiveClusters(3)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/metrics", nil)
	metrics.Handler().ServeHTTP(recorder, request)
	if recorder.Code != 200 {
		t.Fatalf("status = %d", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); !strings.Contains(got, "text/plain") {
		t.Fatalf("Content-Type = %q", got)
	}
	if !strings.Contains(recorder.Body.String(), "rancher_ops_mcp_active_clusters 3") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}
