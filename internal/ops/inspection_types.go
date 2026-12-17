package ops

import "time"

// WorkloadHealthRequest controls a cross-cluster workload health inspection.
type WorkloadHealthRequest struct {
	Clusters        []string
	Namespace       string
	Kinds           []string
	LabelSelector   string
	IncludeInactive bool
	Fresh           bool
	MaxConcurrency  int
	Timeout         time.Duration
}

// WorkloadHealthItem is the health view of one workload.
type WorkloadHealthItem struct {
	ClusterID   string   `json:"cluster_id"`
	ClusterName string   `json:"cluster_name"`
	Namespace   string   `json:"namespace"`
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	Ready       int32    `json:"ready"`
	Desired     int32    `json:"desired"`
	Updated     int32    `json:"updated"`
	Unavailable int32    `json:"unavailable"`
	ReadyRatio  float64  `json:"ready_ratio"`
	Status      string   `json:"status"`
	Age         string   `json:"age,omitempty"`
	Images      []string `json:"images,omitempty"`
}

// HealthWarning is a recent warning event in the inspected namespace.
type HealthWarning struct {
	ClusterID    string `json:"cluster_id"`
	ClusterName  string `json:"cluster_name"`
	Namespace    string `json:"namespace"`
	InvolvedKind string `json:"involved_kind,omitempty"`
	InvolvedName string `json:"involved_name,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Message      string `json:"message,omitempty"`
	Count        int32  `json:"count"`
	LastSeen     string `json:"last_seen,omitempty"`
}

// WorkloadHealthSummary aggregates workload and cluster outcomes.
type WorkloadHealthSummary struct {
	TotalClusters   int   `json:"total_clusters"`
	ScannedClusters int   `json:"scanned_clusters"`
	TotalWorkloads  int   `json:"total_workloads"`
	Healthy         int   `json:"healthy"`
	Degraded        int   `json:"degraded"`
	Progressing     int   `json:"progressing"`
	ScaledToZero    int   `json:"scaled_to_zero"`
	Warnings        int   `json:"warnings"`
	NotFound        int   `json:"not_found"`
	Forbidden       int   `json:"forbidden"`
	Timeout         int   `json:"timeout"`
	Unavailable     int   `json:"unavailable"`
	Error           int   `json:"error"`
	Skipped         int   `json:"skipped"`
	DurationMS      int64 `json:"duration_ms"`
}

// WorkloadHealthResult is the stable MCP response for workload health.
type WorkloadHealthResult struct {
	RequestID string                `json:"request_id,omitempty"`
	Namespace string                `json:"namespace"`
	Summary   WorkloadHealthSummary `json:"summary"`
	Workloads []WorkloadHealthItem  `json:"workloads"`
	Warnings  []HealthWarning       `json:"warnings"`
	Issues    []Issue               `json:"issues"`
	Truncated bool                  `json:"truncated"`
}

// ImageInventoryRequest controls a cross-cluster image inventory.
type ImageInventoryRequest struct {
	Clusters        []string
	Namespace       string
	WorkloadName    string
	LabelSelector   string
	IncludeInactive bool
	Fresh           bool
	MaxConcurrency  int
	Timeout         time.Duration
}

// ImageRecord is one container image found in a workload.
type ImageRecord struct {
	ClusterID     string `json:"cluster_id"`
	ClusterName   string `json:"cluster_name"`
	Namespace     string `json:"namespace"`
	WorkloadKind  string `json:"workload_kind"`
	WorkloadName  string `json:"workload_name"`
	ContainerName string `json:"container_name"`
	ContainerType string `json:"container_type"`
	Image         string `json:"image"`
	Repository    string `json:"repository"`
	Tag           string `json:"tag,omitempty"`
	Digest        string `json:"digest,omitempty"`
}

// ImageInconsistencyValue identifies one image value in an inconsistent group.
type ImageInconsistencyValue struct {
	ClusterID   string `json:"cluster_id"`
	ClusterName string `json:"cluster_name"`
	Image       string `json:"image"`
}

// ImageInconsistency groups different image values for the same workload container.
type ImageInconsistency struct {
	Namespace     string                    `json:"namespace"`
	WorkloadKind  string                    `json:"workload_kind"`
	WorkloadName  string                    `json:"workload_name"`
	ContainerName string                    `json:"container_name"`
	ContainerType string                    `json:"container_type"`
	Values        []ImageInconsistencyValue `json:"values"`
}

// ImageInventorySummary aggregates cross-cluster image inventory outcomes.
type ImageInventorySummary struct {
	TotalClusters   int   `json:"total_clusters"`
	ScannedClusters int   `json:"scanned_clusters"`
	TotalWorkloads  int   `json:"total_workloads"`
	TotalImages     int   `json:"total_images"`
	Inconsistencies int   `json:"inconsistencies"`
	NotFound        int   `json:"not_found"`
	Forbidden       int   `json:"forbidden"`
	Timeout         int   `json:"timeout"`
	Unavailable     int   `json:"unavailable"`
	Error           int   `json:"error"`
	Skipped         int   `json:"skipped"`
	DurationMS      int64 `json:"duration_ms"`
}

// ImageInventoryResult is the stable MCP response for image inventory.
type ImageInventoryResult struct {
	RequestID       string                `json:"request_id,omitempty"`
	Namespace       string                `json:"namespace"`
	Summary         ImageInventorySummary `json:"summary"`
	Images          []ImageRecord         `json:"images"`
	Inconsistencies []ImageInconsistency  `json:"inconsistencies"`
	Issues          []Issue               `json:"issues"`
	Truncated       bool                  `json:"truncated"`
}
