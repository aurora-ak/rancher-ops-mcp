package ops

import "time"

// ConfigLookupRequest controls a workload configuration lookup.
type ConfigLookupRequest struct {
	Workload            string
	Key                 string
	Namespace           string
	Clusters            []string
	IncludeInactive     bool
	Fresh               bool
	IncludeSecretValues bool
	MaxConcurrency      int
	Timeout             time.Duration
}

// ConfigSource identifies where a configuration key was found.
type ConfigSource struct {
	SourceType string `json:"source_type"`
	Name       string `json:"name,omitempty"`
	Key        string `json:"key"`
	Container  string `json:"container,omitempty"`
	EnvName    string `json:"env_name,omitempty"`
	MountPath  string `json:"mount_path,omitempty"`
	Value      string `json:"value,omitempty"`
	Masked     bool   `json:"masked,omitempty"`
	Referenced bool   `json:"referenced"`
	MatchedBy  string `json:"matched_by"`
}

// ConfigWorkloadMatch maps a matched workload to the sources holding the key.
type ConfigWorkloadMatch struct {
	ClusterID      string         `json:"cluster_id"`
	ClusterName    string         `json:"cluster_name"`
	Namespace      string         `json:"namespace"`
	WorkloadKind   string         `json:"workload_kind"`
	WorkloadName   string         `json:"workload_name"`
	NameMatch      string         `json:"name_match"`
	MatchedService string         `json:"matched_service,omitempty"`
	Sources        []ConfigSource `json:"sources"`
}

// ConfigLookupSummary aggregates config lookup outcomes.
type ConfigLookupSummary struct {
	TotalClusters     int   `json:"total_clusters"`
	ScannedClusters   int   `json:"scanned_clusters"`
	WorkloadsMatched  int   `json:"workloads_matched"`
	ConfigMapsChecked int   `json:"configmaps_checked"`
	SecretsChecked    int   `json:"secrets_checked"`
	ValuesFound       int   `json:"values_found"`
	NotFound          int   `json:"not_found"`
	Forbidden         int   `json:"forbidden"`
	Timeout           int   `json:"timeout"`
	Unavailable       int   `json:"unavailable"`
	Error             int   `json:"error"`
	Skipped           int   `json:"skipped"`
	DurationMS        int64 `json:"duration_ms"`
}

// ConfigLookupResult is the stable MCP response for a configuration lookup.
type ConfigLookupResult struct {
	RequestID string                `json:"request_id,omitempty"`
	Workload  string                `json:"workload"`
	Key       string                `json:"key"`
	Namespace string                `json:"namespace,omitempty"`
	Summary   ConfigLookupSummary   `json:"summary"`
	Matches   []ConfigWorkloadMatch `json:"matches"`
	Issues    []Issue               `json:"issues"`
	Truncated bool                  `json:"truncated"`
}
