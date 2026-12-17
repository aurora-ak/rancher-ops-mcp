package ops

import "time"

// ResourceSummaryRequest controls a cross-cluster pod resource aggregation.
type ResourceSummaryRequest struct {
	Clusters        []string
	Namespace       string
	GroupBy         string
	GroupByKey      string
	LabelSelector   string
	IncludeMetrics  bool
	IncludeInactive bool
	Fresh           bool
	MaxConcurrency  int
	Timeout         time.Duration
}

// ResourceSummaryItem aggregates pod resources for one group in one cluster.
type ResourceSummaryItem struct {
	ClusterID          string `json:"cluster_id"`
	ClusterName        string `json:"cluster_name"`
	Group              string `json:"group"`
	PodCount           int    `json:"pod_count"`
	CPURequestMilli    int64  `json:"cpu_request_milli"`
	CPULimitMilli      int64  `json:"cpu_limit_milli"`
	CPUUsageMilli      int64  `json:"cpu_usage_milli,omitempty"`
	MemoryRequestBytes int64  `json:"memory_request_bytes"`
	MemoryLimitBytes   int64  `json:"memory_limit_bytes"`
	MemoryUsageBytes   int64  `json:"memory_usage_bytes,omitempty"`
	MetricsAvailable   bool   `json:"metrics_available"`
}

// ResourceSummarySummary aggregates request-summary outcomes.
type ResourceSummarySummary struct {
	TotalClusters   int   `json:"total_clusters"`
	ScannedClusters int   `json:"scanned_clusters"`
	TotalPods       int   `json:"total_pods"`
	Groups          int   `json:"groups"`
	NotFound        int   `json:"not_found"`
	Forbidden       int   `json:"forbidden"`
	Timeout         int   `json:"timeout"`
	Unavailable     int   `json:"unavailable"`
	Error           int   `json:"error"`
	Skipped         int   `json:"skipped"`
	DurationMS      int64 `json:"duration_ms"`
}

// ResourceSummaryResult is the stable MCP response for resource aggregation.
type ResourceSummaryResult struct {
	RequestID string                 `json:"request_id,omitempty"`
	Namespace string                 `json:"namespace"`
	GroupBy   string                 `json:"group_by"`
	Summary   ResourceSummarySummary `json:"summary"`
	Items     []ResourceSummaryItem  `json:"items"`
	Issues    []Issue                `json:"issues"`
	Truncated bool                   `json:"truncated"`
}
