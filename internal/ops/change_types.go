package ops

import "time"

// PatchOperation is one RFC 6902 JSON Patch operation accepted by a change plan.
type PatchOperation struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

// ChangePlanRequest describes one resource change to preview.
type ChangePlanRequest struct {
	ClusterID  string
	Kind       string
	APIVersion string
	Namespace  string
	Name       string
	Patch      []PatchOperation
}

// ChangePlanResult is the stable MCP response for ops_change_plan.
type ChangePlanResult struct {
	PlanID          string           `json:"plan_id"`
	Status          string           `json:"status"`
	ExpiresAt       string           `json:"expires_at"`
	ClusterID       string           `json:"cluster_id"`
	ClusterName     string           `json:"cluster_name"`
	Kind            string           `json:"kind"`
	APIVersion      string           `json:"api_version"`
	Namespace       string           `json:"namespace"`
	Name            string           `json:"name"`
	ResourceVersion string           `json:"resource_version"`
	Diff            string           `json:"diff"`
	Risk            string           `json:"risk"`
	Warnings        []string         `json:"warnings"`
	Patch           []PatchOperation `json:"patch"`
}

// ChangeApplyRequest executes one confirmed plan.
type ChangeApplyRequest struct {
	PlanID                  string
	Confirmation            string
	ExpectedResourceVersion string
}

// ChangeApplyResult reports a verified write.
type ChangeApplyResult struct {
	PlanID                  string   `json:"plan_id"`
	Status                  string   `json:"status"`
	ClusterID               string   `json:"cluster_id"`
	ClusterName             string   `json:"cluster_name"`
	Kind                    string   `json:"kind"`
	APIVersion              string   `json:"api_version"`
	Namespace               string   `json:"namespace"`
	Name                    string   `json:"name"`
	PreviousResourceVersion string   `json:"previous_resource_version"`
	NewResourceVersion      string   `json:"new_resource_version"`
	Diff                    string   `json:"diff"`
	Warnings                []string `json:"warnings"`
	DurationMS              int64    `json:"duration_ms"`
}

// InternalPlanRecord contains the immutable snapshot used by apply.
type InternalPlanRecord struct {
	Result       ChangePlanResult
	Owner        string
	PatchJSON    []byte
	OriginalHash string
	TargetHash   string
	InProgress   bool
}

// PlanSnapshot is a copy returned from the in-memory plan store.
type PlanSnapshot struct {
	Result       ChangePlanResult
	Owner        string
	PatchJSON    []byte
	OriginalHash string
	TargetHash   string
}

// NewPlanTTL returns the normalized default plan lifetime.
func NewPlanTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return defaultPlanTTL
	}
	return ttl
}
