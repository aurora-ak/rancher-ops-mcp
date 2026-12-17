package ops

import "time"

// DomainRouteRequest controls a domain-to-workload lookup.
type DomainRouteRequest struct {
	Domain          string
	Namespace       string
	Clusters        []string
	IncludeInactive bool
	Fresh           bool
	MaxConcurrency  int
	Timeout         time.Duration
}

// DomainServicePort describes one port exposed by a backend Service.
type DomainServicePort struct {
	Name       string `json:"name,omitempty"`
	Port       int32  `json:"port"`
	TargetPort string `json:"target_port,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
}

// DomainServiceInfo summarizes the Kubernetes Service referenced by an Ingress.
type DomainServiceInfo struct {
	Name         string              `json:"name"`
	Type         string              `json:"type,omitempty"`
	ClusterIP    string              `json:"cluster_ip,omitempty"`
	ExternalName string              `json:"external_name,omitempty"`
	Ports        []DomainServicePort `json:"ports"`
	Selector     map[string]string   `json:"selector,omitempty"`
}

// DomainWorkload is one workload selected by a backend Service.
type DomainWorkload struct {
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

// DomainRouteMatch is one Ingress route whose host matches the requested domain.
type DomainRouteMatch struct {
	ClusterID       string             `json:"cluster_id"`
	ClusterName     string             `json:"cluster_name"`
	Namespace       string             `json:"namespace"`
	IngressName     string             `json:"ingress_name"`
	IngressClass    string             `json:"ingress_class,omitempty"`
	Host            string             `json:"host"`
	HostPattern     string             `json:"host_pattern"`
	MatchType       string             `json:"match_type"`
	TLS             bool               `json:"tls"`
	TLSSecret       string             `json:"tls_secret,omitempty"`
	Path            string             `json:"path"`
	PathType        string             `json:"path_type,omitempty"`
	BackendService  string             `json:"backend_service,omitempty"`
	BackendPort     string             `json:"backend_port,omitempty"`
	BackendResource string             `json:"backend_resource,omitempty"`
	ServiceStatus   Status             `json:"service_status,omitempty"`
	Service         *DomainServiceInfo `json:"service,omitempty"`
	Workloads       []DomainWorkload   `json:"workloads"`
}

// DomainRouteSummary aggregates domain lookup outcomes.
type DomainRouteSummary struct {
	TotalClusters   int   `json:"total_clusters"`
	ScannedClusters int   `json:"scanned_clusters"`
	Ingresses       int   `json:"ingresses"`
	Matches         int   `json:"matches"`
	NotFound        int   `json:"not_found"`
	Forbidden       int   `json:"forbidden"`
	Timeout         int   `json:"timeout"`
	Unavailable     int   `json:"unavailable"`
	Error           int   `json:"error"`
	Skipped         int   `json:"skipped"`
	DurationMS      int64 `json:"duration_ms"`
}

// DomainRouteResult is the stable MCP response for a domain lookup.
type DomainRouteResult struct {
	RequestID string             `json:"request_id,omitempty"`
	Host      string             `json:"host"`
	Namespace string             `json:"namespace,omitempty"`
	Summary   DomainRouteSummary `json:"summary"`
	Matches   []DomainRouteMatch `json:"matches"`
	Issues    []Issue            `json:"issues"`
	Truncated bool               `json:"truncated"`
}
