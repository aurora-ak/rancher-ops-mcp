// Package ops implements bounded multi-cluster read operations.
package ops

import "time"

// Status is the normalized per-cluster outcome.
type Status string

const (
	StatusFound       Status = "found"
	StatusNotFound    Status = "not_found"
	StatusForbidden   Status = "forbidden"
	StatusTimeout     Status = "timeout"
	StatusUnavailable Status = "unavailable"
	StatusError       Status = "error"
	StatusSkipped     Status = "skipped"
)

// Config contains server-side limits and defaults for ops tools.
type Config struct {
	MaxConcurrency    int
	PerClusterTimeout time.Duration
	FanoutTimeout     time.Duration
	PlanTTL           time.Duration
	ShowSensitiveData bool
}

// NamespaceSearchRequest is the normalized input for a namespace search.
type NamespaceSearchRequest struct {
	Name            string
	Clusters        []string
	IncludeInactive bool
	Fresh           bool
	MaxConcurrency  int
	Timeout         time.Duration
}

// Summary counts all result classes without collapsing errors into not-found.
type Summary struct {
	Total       int   `json:"total"`
	Found       int   `json:"found"`
	NotFound    int   `json:"not_found"`
	Forbidden   int   `json:"forbidden"`
	Timeout     int   `json:"timeout"`
	Unavailable int   `json:"unavailable"`
	Error       int   `json:"error"`
	Skipped     int   `json:"skipped"`
	DurationMS  int64 `json:"duration_ms"`
}

// NamespaceMatch identifies a cluster where the namespace exists.
type NamespaceMatch struct {
	ClusterID   string `json:"cluster_id"`
	ClusterName string `json:"cluster_name"`
	Status      Status `json:"status"`
	ProjectID   string `json:"project_id,omitempty"`
}

// Issue describes a non-success outcome that must remain visible to callers.
type Issue struct {
	ClusterID   string `json:"cluster_id"`
	ClusterName string `json:"cluster_name"`
	Status      Status `json:"status"`
	Message     string `json:"message"`
	Retryable   bool   `json:"retryable"`
}

// NamespaceSearchResult is the stable MCP tool response.
type NamespaceSearchResult struct {
	RequestID string           `json:"request_id,omitempty"`
	Name      string           `json:"name"`
	Summary   Summary          `json:"summary"`
	Matches   []NamespaceMatch `json:"matches"`
	Issues    []Issue          `json:"issues"`
}
