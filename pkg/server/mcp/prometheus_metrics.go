package mcp

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	opsservice "github.com/futuretea/rancher-mcp-server/internal/ops"
)

var prometheusDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type toolCallMetricKey struct {
	tool      string
	operation string
	result    string
}

type toolDurationMetricKey struct {
	tool      string
	operation string
}

type toolDurationHistogram struct {
	buckets []uint64
	count   uint64
	sum     float64
}

// PrometheusMetrics is an in-process, low-cardinality Prometheus text exporter.
// It deliberately labels metrics by tool, operation, result, and status only.
type PrometheusMetrics struct {
	mu             sync.Mutex
	toolCalls      map[toolCallMetricKey]uint64
	durations      map[toolDurationMetricKey]*toolDurationHistogram
	clusterErrors  map[opsservice.Status]uint64
	policyDenials  uint64
	activeClusters int
}

// NewPrometheusMetrics creates an empty metrics registry.
func NewPrometheusMetrics() *PrometheusMetrics {
	return &PrometheusMetrics{
		toolCalls:     make(map[toolCallMetricKey]uint64),
		durations:     make(map[toolDurationMetricKey]*toolDurationHistogram),
		clusterErrors: make(map[opsservice.Status]uint64),
	}
}

// RecordTool records one completed MCP tool invocation.
func (m *PrometheusMetrics) RecordTool(tool, operation, result string, duration time.Duration) {
	if m == nil {
		return
	}
	seconds := duration.Seconds()
	if seconds < 0 {
		seconds = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolCalls[toolCallMetricKey{tool: tool, operation: operation, result: result}]++
	key := toolDurationMetricKey{tool: tool, operation: operation}
	histogram := m.durations[key]
	if histogram == nil {
		histogram = &toolDurationHistogram{buckets: make([]uint64, len(prometheusDurationBuckets))}
		m.durations[key] = histogram
	}
	histogram.count++
	histogram.sum += seconds
	for index, upperBound := range prometheusDurationBuckets {
		if seconds <= upperBound {
			histogram.buckets[index]++
			break
		}
	}
}

// RecordClusterResult records non-success per-cluster outcomes.
func (m *PrometheusMetrics) RecordClusterResult(status opsservice.Status) {
	if m == nil {
		return
	}
	switch status {
	case opsservice.StatusForbidden, opsservice.StatusTimeout,
		opsservice.StatusUnavailable, opsservice.StatusError:
		m.mu.Lock()
		m.clusterErrors[status]++
		m.mu.Unlock()
	}
}

// RecordPolicyDenial records one cluster or namespace policy denial.
func (m *PrometheusMetrics) RecordPolicyDenial() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.policyDenials++
	m.mu.Unlock()
}

// SetActiveClusters updates the last observed cluster catalog size.
func (m *PrometheusMetrics) SetActiveClusters(count int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.activeClusters = count
	m.mu.Unlock()
}

// Handler exposes the metrics in Prometheus text exposition format.
func (m *PrometheusMetrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(m.Render()))
	})
}

// Render returns a deterministic Prometheus text exposition snapshot.
func (m *PrometheusMetrics) Render() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var output strings.Builder
	output.WriteString("# HELP rancher_ops_mcp_tool_calls_total Total MCP tool calls.\n")
	output.WriteString("# TYPE rancher_ops_mcp_tool_calls_total counter\n")
	callKeys := make([]toolCallMetricKey, 0, len(m.toolCalls))
	for key := range m.toolCalls {
		callKeys = append(callKeys, key)
	}
	sort.Slice(callKeys, func(i, j int) bool {
		left, right := callKeys[i], callKeys[j]
		if left.tool != right.tool {
			return left.tool < right.tool
		}
		if left.operation != right.operation {
			return left.operation < right.operation
		}
		return left.result < right.result
	})
	for _, key := range callKeys {
		fmt.Fprintf(&output,
			"rancher_ops_mcp_tool_calls_total{tool=%s,operation=%s,result=%s} %d\n",
			prometheusQuoted(key.tool), prometheusQuoted(key.operation), prometheusQuoted(key.result), m.toolCalls[key],
		)
	}

	output.WriteString("# HELP rancher_ops_mcp_tool_duration_seconds MCP tool call latency.\n")
	output.WriteString("# TYPE rancher_ops_mcp_tool_duration_seconds histogram\n")
	durationKeys := make([]toolDurationMetricKey, 0, len(m.durations))
	for key := range m.durations {
		durationKeys = append(durationKeys, key)
	}
	sort.Slice(durationKeys, func(i, j int) bool {
		if durationKeys[i].tool != durationKeys[j].tool {
			return durationKeys[i].tool < durationKeys[j].tool
		}
		return durationKeys[i].operation < durationKeys[j].operation
	})
	for _, key := range durationKeys {
		histogram := m.durations[key]
		var cumulative uint64
		for index, upperBound := range prometheusDurationBuckets {
			cumulative += histogram.buckets[index]
			fmt.Fprintf(&output,
				"rancher_ops_mcp_tool_duration_seconds_bucket{tool=%s,operation=%s,le=%s} %d\n",
				prometheusQuoted(key.tool), prometheusQuoted(key.operation),
				prometheusQuoted(fmt.Sprintf("%g", upperBound)), cumulative,
			)
		}
		fmt.Fprintf(&output,
			"rancher_ops_mcp_tool_duration_seconds_bucket{tool=%s,operation=%s,le=\"+Inf\"} %d\n",
			prometheusQuoted(key.tool), prometheusQuoted(key.operation), histogram.count,
		)
		fmt.Fprintf(&output,
			"rancher_ops_mcp_tool_duration_seconds_sum{tool=%s,operation=%s} %g\n",
			prometheusQuoted(key.tool), prometheusQuoted(key.operation), histogram.sum,
		)
		fmt.Fprintf(&output,
			"rancher_ops_mcp_tool_duration_seconds_count{tool=%s,operation=%s} %d\n",
			prometheusQuoted(key.tool), prometheusQuoted(key.operation), histogram.count,
		)
	}

	output.WriteString("# HELP rancher_ops_mcp_cluster_request_errors_total Per-cluster query errors.\n")
	output.WriteString("# TYPE rancher_ops_mcp_cluster_request_errors_total counter\n")
	statuses := make([]string, 0, len(m.clusterErrors))
	for status := range m.clusterErrors {
		statuses = append(statuses, string(status))
	}
	sort.Strings(statuses)
	for _, status := range statuses {
		fmt.Fprintf(&output,
			"rancher_ops_mcp_cluster_request_errors_total{status=%s} %d\n",
			prometheusQuoted(status), m.clusterErrors[opsservice.Status(status)],
		)
	}
	output.WriteString("# HELP rancher_ops_mcp_policy_denials_total Policy denials before backend access.\n")
	output.WriteString("# TYPE rancher_ops_mcp_policy_denials_total counter\n")
	fmt.Fprintf(&output, "rancher_ops_mcp_policy_denials_total %d\n", m.policyDenials)
	output.WriteString("# HELP rancher_ops_mcp_active_clusters Last observed Rancher cluster catalog size.\n")
	output.WriteString("# TYPE rancher_ops_mcp_active_clusters gauge\n")
	fmt.Fprintf(&output, "rancher_ops_mcp_active_clusters %d\n", m.activeClusters)
	return output.String()
}

func prometheusLabel(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\n", "\\n")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	return value
}

func prometheusQuoted(value string) string {
	return `"` + prometheusLabel(value) + `"`
}
